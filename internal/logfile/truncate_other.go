//go:build !windows

package logfile

import "os"

// truncateSegment cuts the active segment f to size and fsyncs it, through
// f itself: an O_APPEND handle may be truncated here.
func truncateSegment(f *os.File, size int64) error {
	if err := f.Truncate(size); err != nil {
		return err
	}
	return f.Sync()
}
