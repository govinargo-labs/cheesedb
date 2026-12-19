package private

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestMadePrivate(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "a", "b")
	if err := MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := MkdirAll(dir); err != nil {
		t.Fatalf("again: %v", err)
	}
	for _, d := range []string{filepath.Join(root, "a"), dir} {
		if err := Check(d); err != nil {
			t.Error(err)
		}
	}
	if err := Mkdir(dir); !errors.Is(err, fs.ErrExist) {
		t.Errorf("Mkdir on an existing folder = %v, want ErrExist", err)
	}

	f, err := CreateNew(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("secret"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := Check(f.Name()); err != nil {
		t.Error(err)
	}
	if _, err := CreateNew(f.Name()); !errors.Is(err, fs.ErrExist) {
		t.Errorf("CreateNew on an existing file = %v, want ErrExist", err)
	}
}

// A file that others can read, outside any private folder: WriteFile over
// it, and Restrict on it, leave it open to this user only.
func TestReplacesOpenFile(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"written", "restricted"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := Check(path); err == nil {
			t.Fatalf("%s: a 0644 file passes Check", name)
		}
	}
	if err := WriteFile(filepath.Join(dir, "written"), []byte("new")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "written")); string(b) != "new" {
		t.Errorf("content %q", b)
	}
	if err := Restrict(filepath.Join(dir, "restricted")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"written", "restricted"} {
		if err := Check(filepath.Join(dir, name)); err != nil {
			t.Error(err)
		}
	}
}
