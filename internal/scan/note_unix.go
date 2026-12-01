//go:build unix

package scan

import (
	"os"
	"syscall"
)

// openNote opens the mark at path for reading without following a symlink
// and without waiting for a writer when it is a FIFO.
func openNote(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
