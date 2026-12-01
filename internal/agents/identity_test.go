package agents

import (
	"os"
	"path/filepath"
	"testing"
)

// TestBusyInComparesByIdentity finds an agent whose working directory names
// the root in other case, on a file system that ignores case.
func TestBusyInComparesByIdentity(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "App")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "app")
	if _, err := os.Stat(other); err != nil {
		t.Skip("the file system does not ignore case")
	}
	if !busyIn(root, []string{filepath.Join(other, "sub")}) {
		t.Error("an agent in the root, named in other case, is not busy")
	}
	if busyIn(root, []string{dir}) {
		t.Error("an agent above the root is busy")
	}
}
