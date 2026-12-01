//go:build !unix

package scan

import (
	"errors"
	"os"
)

// openNote opens the mark at path for reading when it is a regular file.
// Without O_NOFOLLOW, it checks the path first; readNote checks the file again.
func openNote(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	return os.Open(path)
}
