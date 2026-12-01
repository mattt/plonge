//go:build unix

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestProtectNewMarkUsesUmask creates a first mark with a note
// with the mode that the umask allows, as a plain create would.
func TestProtectNewMarkUsesUmask(t *testing.T) {
	home := setup(t)
	project := filepath.Join(home, "app")
	gitInit(t, project)
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"protect", project, "--note", "private"}, &stdout, &stderr); code != 0 {
		t.Fatalf("protect = %d: %s", code, stderr.String())
	}
	mark := filepath.Join(project, ".git", "plonge-protect")
	info, err := os.Lstat(mark)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v; want 0600", info.Mode(), err)
	}
	if body, _ := os.ReadFile(mark); string(body) != "private\n" {
		t.Errorf("mark %q", body)
	}
}
