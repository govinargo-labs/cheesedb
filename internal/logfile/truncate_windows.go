//go:build windows

package logfile

import (
	"errors"
	"os"
)

// truncateSegment cuts the active segment f to size and fsyncs it.
//
// On Windows the Go standard library opens an O_APPEND file with append
// rights only, without the plain write right that truncation needs, so
// f.Truncate fails with "Access is denied". The cut goes through a second,
// short-lived handle opened for writing instead. f stays open and valid:
// it is the same file, and its next append lands at the new end.
func truncateSegment(f *os.File, size int64) error {
	w, err := os.OpenFile(f.Name(), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if err := w.Truncate(size); err != nil {
		w.Close()
		return err
	}
	return errors.Join(w.Sync(), w.Close())
}
