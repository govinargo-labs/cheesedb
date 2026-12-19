//go:build !windows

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
// The old file stays open through the rename: it keeps reading the old
// version, so readers are never blocked by the rename itself, only by
// the swap. A failed rename leaves the log as it was.
func (l *Log) replaceSegment(n int, tmp string, flag int, install func()) error {
	path := filepath.Join(l.dir, segmentName(n))
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := syncDir(l.dir); err != nil {
		return l.failRedact(n, err)
	}
	nf, err := os.OpenFile(path, flag, 0)
	if err != nil {
		return l.failRedact(n, err)
	}

	// Swap under the write lock: readers hold the read lock through their
	// reads, so none is using the old file or the old offsets now.
	old := l.segs[n-1]
	l.mu.Lock()
	l.segs[n-1] = nf
	install()
	l.mu.Unlock()
	if err := old.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		return l.failRedact(n, err)
	}
	return nil
}
