//go:build !unix

package scan

import "io/fs"

// fileKey reports false: this system does not give plonge an inode.
// Callers then compare with os.SameFile or by path.
func fileKey(info fs.FileInfo) (inode, bool) {
	return inode{}, false
}
