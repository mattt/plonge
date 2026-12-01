package scan

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// fakeLstat returns an lstat for IsGitDir that finds the folders in dirs
// and the files in files, and fails with fail for the name failing.
// It reads their metadata from a folder and a file that it makes,
// so that neither is a symlink, as /tmp is on macOS.
func fakeLstat(t *testing.T, dirs, files []string, failing string, fail error) func(string) (fs.FileInfo, error) {
	t.Helper()
	base := t.TempDir()
	dir, file := filepath.Join(base, "dir"), filepath.Join(base, "file")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return func(name string) (fs.FileInfo, error) {
		switch {
		case name == failing:
			return nil, fail
		case slices.Contains(dirs, name):
			return os.Lstat(dir)
		case slices.Contains(files, name):
			return os.Lstat(file)
		}
		return nil, fs.ErrNotExist
	}
}

func TestIsGitDirFailsClosed(t *testing.T) {
	eio := &fs.PathError{Op: "lstat", Path: "x", Err: syscall.EIO}
	for _, tc := range []struct {
		name          string
		dirs, files   []string
		failing       string
		want, wantErr bool
	}{
		{"bare repository", []string{"objects", "refs"}, []string{"HEAD"}, "", true, false},
		{"linked worktree", nil, []string{"HEAD", "commondir"}, "", true, false},
		{"no HEAD", []string{"objects", "refs"}, nil, "", false, false},
		{"HEAD is a folder", []string{"HEAD", "objects", "refs"}, nil, "", false, false},
		{"plain folder", nil, []string{"HEAD"}, "", false, false},
		{"HEAD cannot be read", []string{"objects", "refs"}, nil, "HEAD", false, true},
		{"objects cannot be read", []string{"refs"}, []string{"HEAD"}, "objects", false, true},
		{"refs cannot be read", []string{"objects"}, []string{"HEAD"}, "refs", false, true},
		{"commondir cannot be read", nil, []string{"HEAD"}, "commondir", false, true},
		{"gitdir cannot be read", nil, []string{"HEAD"}, "gitdir", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := IsGitDir(fakeLstat(t, tc.dirs, tc.files, tc.failing, eio))
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("IsGitDir = %v, %v; want %v, error %v", got, err, tc.want, tc.wantErr)
			}
			if tc.wantErr && !errors.Is(err, syscall.EIO) {
				t.Errorf("err = %v, want it to wrap EIO", err)
			}
		})
	}
}

func TestGitRefusalFailsClosedBesideHEAD(t *testing.T) {
	// A bare repository in a cache, whose objects folder cannot be checked.
	dir := t.TempDir()
	bare := filepath.Join(dir, "repo.git")
	for _, d := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(bare, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bare, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := GitRefusal(dir); !strings.Contains(got, "a Git directory") {
		t.Fatalf("refusal = %q", got)
	}
	for _, name := range []string{"objects", "refs", "commondir", "gitdir"} {
		t.Run(name, func(t *testing.T) {
			gitLstat = func(path string) (fs.FileInfo, error) {
				if filepath.Base(path) == name {
					return nil, &fs.PathError{Op: "lstat", Path: path, Err: syscall.EIO}
				}
				return os.Lstat(path)
			}
			t.Cleanup(func() { gitLstat = os.Lstat })
			if got := GitRefusal(dir); !strings.HasPrefix(got, "cannot check for Git repositories: cannot check "+name) {
				t.Errorf("refusal = %q", got)
			}
		})
	}
}
