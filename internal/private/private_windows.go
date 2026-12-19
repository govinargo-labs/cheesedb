//go:build windows

package private

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// advapi32 is a Known DLL that the Go runtime has already loaded, so this
// finds the system copy, never one planted next to the program.
var (
	advapi32          = syscall.NewLazyDLL("advapi32.dll")
	procFromSDDL      = advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	procToSDDL        = advapi32.NewProc("ConvertSecurityDescriptorToStringSecurityDescriptorW")
	procGetFileSec    = advapi32.NewProc("GetFileSecurityW")
	procSetFileSec    = advapi32.NewProc("SetFileSecurityW")
	errNotPrivate     = errors.New("others can open it")
	daclInformation   = uintptr(0x4)        // DACL_SECURITY_INFORMATION
	protectedDACLInfo = uintptr(0x80000000) // PROTECTED_DACL_SECURITY_INFORMATION
)

// userSID returns the current user's security id, such as S-1-5-21-....
func userSID() (string, error) {
	t, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return "", err
	}
	defer t.Close()
	u, err := t.GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String()
}

// descriptor builds a security descriptor that allows this user full
// access and no one else anything. "P" protects it: nothing is inherited
// from the folder above. A folder's entry is inherited by files and
// folders made inside it (OICI). The caller frees it with LocalFree.
func descriptor(folder bool) (uintptr, error) {
	sid, err := userSID()
	if err != nil {
		return 0, err
	}
	inherit := ""
	if folder {
		inherit = "OICI"
	}
	s, err := syscall.UTF16PtrFromString(fmt.Sprintf("D:P(A;%s;FA;;;%s)", inherit, sid))
	if err != nil {
		return 0, err
	}
	var sd uintptr
	if r, _, e := procFromSDDL.Call(uintptr(unsafe.Pointer(s)), 1, uintptr(unsafe.Pointer(&sd)), 0); r == 0 {
		return 0, e
	}
	return sd, nil
}

func attributes(sd uintptr) *syscall.SecurityAttributes {
	return &syscall.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(syscall.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}
}

// Mkdir creates the folder path, open to this user only, from the moment
// it exists.
func Mkdir(path string) error {
	sd, err := descriptor(true)
	if err != nil {
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	defer syscall.LocalFree(syscall.Handle(sd))
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	if err := syscall.CreateDirectory(p, attributes(sd)); err != nil {
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}

// MkdirAll creates path and any missing folders above it, each open to
// this user only. Folders that already exist are left as they are.
func MkdirAll(path string) error {
	if fi, err := os.Stat(path); err == nil {
		if fi.IsDir() {
			return nil
		}
		return &os.PathError{Op: "mkdir", Path: path, Err: syscall.ENOTDIR}
	}
	if parent := filepath.Dir(path); parent != path {
		if err := MkdirAll(parent); err != nil {
			return err
		}
	}
	if err := Mkdir(path); err != nil {
		// Made by someone else meanwhile: fine if it is a folder.
		if fi, serr := os.Stat(path); serr == nil && fi.IsDir() {
			return nil
		}
		return err
	}
	return nil
}

// CreateNew creates the file path for writing, open to this user only from
// the moment it exists, and fails if it already exists.
func CreateNew(path string) (*os.File, error) {
	sd, err := descriptor(false)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer syscall.LocalFree(syscall.Handle(sd))
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_WRITE, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE,
		attributes(sd), syscall.CREATE_NEW, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

// WriteFile writes data to path, open to this user only. An existing file
// is removed first: Windows keeps an existing file's access list when it is
// overwritten, and that list may let others in.
func WriteFile(path string, data []byte) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := CreateNew(path)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Restrict makes an existing file, such as a socket, open to this user
// only, replacing its access list.
func Restrict(path string) error {
	sd, err := descriptor(false)
	if err != nil {
		return &os.PathError{Op: "restrict", Path: path, Err: err}
	}
	defer syscall.LocalFree(syscall.Handle(sd))
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return &os.PathError{Op: "restrict", Path: path, Err: err}
	}
	if r, _, e := procSetFileSec.Call(uintptr(unsafe.Pointer(p)), daclInformation|protectedDACLInfo, sd); r == 0 {
		return &os.PathError{Op: "restrict", Path: path, Err: e}
	}
	return nil
}

// Check returns an error unless only this user can open path: every entry
// of its access list must allow this user, and nothing may be inherited
// from the folder above.
func Check(path string) error {
	sddl, err := accessList(path)
	if err != nil {
		return &os.PathError{Op: "check", Path: path, Err: err}
	}
	sid, err := sddlSID()
	if err != nil {
		return err
	}
	flags, aces, _ := strings.Cut(strings.TrimPrefix(sddl, "D:"), "(")
	if !strings.HasPrefix(sddl, "D:") || !strings.Contains(flags, "P") || aces == "" {
		return fmt.Errorf("%s: %w (access list %s)", path, errNotPrivate, sddl)
	}
	for _, ace := range strings.Split(strings.TrimSuffix(aces, ")"), ")(") {
		if !strings.HasPrefix(ace, "A;") || !strings.HasSuffix(ace, ";"+sid) {
			return fmt.Errorf("%s: %w (access list %s)", path, errNotPrivate, sddl)
		}
	}
	return nil
}

// sddlSID returns this user's id as Windows writes it in an access list.
// That is not always the S-1-5-... form: some accounts get a short alias,
// such as LA for the built-in Administrator. So it is read back from the
// descriptor this package sets.
func sddlSID() (string, error) {
	sd, err := descriptor(false)
	if err != nil {
		return "", err
	}
	defer syscall.LocalFree(syscall.Handle(sd))
	sddl, err := toSDDL(sd)
	if err != nil {
		return "", err
	}
	_, sid, ok := strings.Cut(sddl, ";;;")
	if !ok {
		return "", fmt.Errorf("unexpected access list %s", sddl)
	}
	return strings.TrimSuffix(sid, ")"), nil
}

// accessList returns path's access list in SDDL, such as
// D:P(A;;FA;;;S-1-5-21-...).
func accessList(path string) (string, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	var need uint32
	procGetFileSec.Call(uintptr(unsafe.Pointer(p)), daclInformation, 0, 0, uintptr(unsafe.Pointer(&need)))
	if need == 0 {
		return "", errors.New("cannot read the access list")
	}
	buf := make([]byte, need)
	if r, _, e := procGetFileSec.Call(uintptr(unsafe.Pointer(p)), daclInformation,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(need), uintptr(unsafe.Pointer(&need))); r == 0 {
		return "", e
	}
	sddl, err := toSDDL(uintptr(unsafe.Pointer(&buf[0])))
	runtime.KeepAlive(buf) // only a uintptr points at it during the call
	return sddl, err
}

// toSDDL writes the access list of the security descriptor sd as text.
func toSDDL(sd uintptr) (string, error) {
	var s *uint16
	if r, _, e := procToSDDL.Call(sd, 1, daclInformation, uintptr(unsafe.Pointer(&s)), 0); r == 0 {
		return "", e
	}
	defer syscall.LocalFree(syscall.Handle(unsafe.Pointer(s)))
	return syscall.UTF16ToString(unsafe.Slice(s, wcslen(s))), nil
}

func wcslen(s *uint16) int {
	n := 0
	for p := unsafe.Pointer(s); *(*uint16)(p) != 0; p = unsafe.Add(p, 2) {
		n++
	}
	return n
}
