//go:build unix

package scan

import (
	"io/fs"
	"syscall"
)

// fileKey returns the device and inode of info, and false when the system
// does not report them.
func fileKey(info fs.FileInfo) (inode, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return inode{}, false
	}
	return inode{dev: uint64(st.Dev), ino: uint64(st.Ino)}, true
}
