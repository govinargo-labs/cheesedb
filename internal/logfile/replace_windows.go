//go:build windows

package logfile

import (
	"errors"
	"os"
	"path/filepath"
)

// replaceSegment puts the finished copy tmp in place of segment n and
// switches this Log to it. install moves the offsets (and the size of the
// active segment) to the new file; it runs under the write lock.
//
// Windows refuses to rename over a file that is open ("Access is
// denied"), so the old file is closed first. The write lock is held from
// the close to the reopen: readers hold the read lock through their
// reads, so none can use the closed file. Reads wait for one close,
// rename and open.
//
// If the close or the rename fails, the old segment is still on disk
// unchanged: it is reopened and put back, and the log stays usable. A
// rename also fails while another handle has the segment open, so it first
// waits for a running Verify, and writes wait with it. For a handle of
// another program, the erase reports the error and the next Open retries it.
func (l *Log) replaceSegment(n int, tmp string, flag int, install func()) error {
	path := filepath.Join(l.dir, segmentName(n))
	l.checking.Lock()
	defer l.checking.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()

	putBack := func(err error) error {
		os.Remove(tmp)
		f, openErr := os.OpenFile(path, flag, 0)
		if openErr != nil {
			// The old file is closed and cannot be reopened: reads of
			// this segment fail with "file already closed" until the
			// log is reopened.
			return l.failRedact(n, errors.Join(err, openErr))
		}
		l.segs[n-1] = f
		return err
	}
	if err := l.segs[n-1].Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		return putBack(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return putBack(err)
	}
	if err := syncDir(l.dir); err != nil { // a no-op on Windows; kept for symmetry
		return l.failRedact(n, err)
	}
	nf, err := os.OpenFile(path, flag, 0)
	if err != nil {
		return l.failRedact(n, err)
	}
	l.segs[n-1] = nf
	install()
	return nil
}
