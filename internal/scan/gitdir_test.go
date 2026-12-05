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
			saved := gitLstat
			gitLstat = func(dir, n string) (fs.FileInfo, error) {
				if n == name {
					return nil, &fs.PathError{Op: "lstat", Path: filepath.Join(dir, n), Err: syscall.EIO}
				}
				return saved(dir, n)
			}
			t.Cleanup(func() { gitLstat = saved })
			if got := GitRefusal(dir); !strings.HasPrefix(got, "cannot check for Git repositories: cannot check "+name) {
				t.Errorf("refusal = %q", got)
			}
		})
	}
}

// makeCaseVariantRepos makes, in a new cache folder, a repository whose
// Git directory is .GIT with head in it, and a bare repository with head,
// whose names differ from Git's only in case.
func makeCaseVariantRepos(t *testing.T) (cache, worktree string) {
	t.Helper()
	cache = t.TempDir()
	worktree = filepath.Join(cache, "pkg")
	for _, gitDir := range []string{filepath.Join(worktree, ".GIT"), filepath.Join(cache, "repo.git")} {
		for _, d := range []string{"objects", "refs"} {
			if err := os.MkdirAll(filepath.Join(gitDir, d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(gitDir, "head"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return cache, worktree
}

// TestGitRefusalCaseInsensitiveVolume checks, on a case-insensitive volume
// such as macOS's default APFS, that a .GIT folder and a head file,
// which Git reads as .git and HEAD, keep a cache from deletion.
func TestGitRefusalCaseInsensitiveVolume(t *testing.T) {
	cache, worktree := makeCaseVariantRepos(t)
	if _, err := os.Lstat(filepath.Join(worktree, ".git")); err != nil {
		t.Skipf("the volume of %s is case-sensitive: %v", cache, err)
	}
	if got := GitRefusal(cache); got != "contains a Git repository at pkg" {
		t.Errorf("refusal = %q", got)
	}
	if err := os.RemoveAll(filepath.Join(worktree, ".GIT")); err != nil {
		t.Fatal(err)
	}
	if got := GitRefusal(cache); got != "contains a Git directory at repo.git" {
		t.Errorf("refusal = %q", got)
	}
}

// TestGitRefusalUsesLookup acts as a case-insensitive volume with an injected
// lookup, so it runs on every volume.
func TestGitRefusalUsesLookup(t *testing.T) {
	cache, worktree := makeCaseVariantRepos(t)
	lookUpWithoutCase(t)
	if got := GitRefusal(cache); got != "contains a Git repository at pkg" {
		t.Errorf("refusal = %q", got)
	}
	if _, reasons := GuardedSizes([]string{cache}, []bool{true}, nil); reasons[0] != "contains a Git repository at pkg" {
		t.Errorf("GuardedSizes reason = %q", reasons[0])
	}
	if err := os.RemoveAll(filepath.Join(worktree, ".GIT")); err != nil {
		t.Fatal(err)
	}
	if got := GitRefusal(cache); got != "contains a Git directory at repo.git" {
		t.Errorf("refusal = %q", got)
	}
}

// lookUpWithoutCase replaces gitLstat, for the rest of the test,
// with a lookup that compares names without case,
// as a case-insensitive volume does.
func lookUpWithoutCase(t *testing.T) {
	saved := gitLstat
	gitLstat = func(dir, name string) (fs.FileInfo, error) {
		ents, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, e := range ents {
			if strings.EqualFold(e.Name(), name) {
				return os.Lstat(filepath.Join(dir, e.Name()))
			}
		}
		return nil, &fs.PathError{Op: "lstat", Path: filepath.Join(dir, name), Err: fs.ErrNotExist}
	}
	t.Cleanup(func() { gitLstat = saved })
}

// TestGitRefusalKeepNameCase checks that a keep name of HEAD,
// which delete_contents leaves only for an entry with that exact name,
// does not let a Git directory with a head file through.
func TestGitRefusalKeepNameCase(t *testing.T) {
	cache := t.TempDir()
	for _, d := range []string{"objects", "refs"} {
		if err := os.Mkdir(filepath.Join(cache, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cache, "head"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lookUpWithoutCase(t)
	if got := GitRefusal(cache, "HEAD"); got != "is a Git directory" {
		t.Errorf("refusal = %q", got)
	}
}

// TestGitRefusalLookupFails checks that a failed lookup of .git or HEAD,
// which could hide a repository, refuses the cache.
func TestGitRefusalLookupFails(t *testing.T) {
	cache := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cache, "pkg", "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := GitRefusal(cache); got != "" {
		t.Fatalf("refusal of a cache without Git = %q", got)
	}
	for _, name := range []string{".git", "HEAD"} {
		t.Run(name, func(t *testing.T) {
			saved := gitLstat
			gitLstat = func(dir, n string) (fs.FileInfo, error) {
				if n == name && filepath.Base(dir) == "lib" {
					return nil, &fs.PathError{Op: "lstat", Path: filepath.Join(dir, n), Err: syscall.EIO}
				}
				return saved(dir, n)
			}
			t.Cleanup(func() { gitLstat = saved })
			if got := GitRefusal(cache); !strings.HasPrefix(got, "cannot check for Git repositories: cannot check "+name+":") {
				t.Errorf("refusal = %q", got)
			}
		})
	}
}

// TestGitRefusalOfAGitEntry checks that GitRefusal refuses a walk root
// that is itself a .git entry of any type or the HEAD of a Git directory,
// as the tmpdir rule passes single entries of the temporary directory,
// with the names that Git uses and, through a lookup without case,
// with names that differ from them only in case.
func TestGitRefusalOfAGitEntry(t *testing.T) {
	for _, tc := range []struct {
		name, entry string
		make        func(t *testing.T, path string)
		want        string
	}{
		{".git file", ".git", writeFile("gitdir: /elsewhere\n"), "contains a Git repository at .."},
		{".git symlink", ".git", symlinkTo("/elsewhere"), "contains a Git repository at .."},
		{".git directory", ".git", mkdir, "contains a Git repository at .."},
		{"HEAD beside commondir", "HEAD", headBeside("commondir"), "contains a Git directory at .."},
		{"HEAD beside objects and refs", "HEAD", headBeside("objects", "refs"), "contains a Git directory at .."},
		{".GIT file", ".GIT", writeFile("gitdir: /elsewhere\n"), "contains a Git repository at .."},
		{".Git symlink", ".Git", symlinkTo("/elsewhere"), "contains a Git repository at .."},
		{".GIT directory", ".GIT", mkdir, "contains a Git repository at .."},
		{"head beside commondir", "head", headBeside("commondir"), "contains a Git directory at .."},
		// A HEAD that is not in a Git directory, and a folder beside
		// a Git repository's .git, as a cache in a work tree is.
		{"HEAD alone", "HEAD", headBeside(), ""},
		{"folder in a work tree", "node_modules", inWorkTree, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), tc.entry)
			tc.make(t, path)
			lookUpWithoutCase(t)
			if got := GitRefusal(path); got != tc.want {
				t.Errorf("GitRefusal(%s) = %q, want %q", tc.entry, got, tc.want)
			}
			if _, reasons := GuardedSizes([]string{path}, []bool{true}, nil); reasons[0] != tc.want {
				t.Errorf("GuardedSizes reason = %q, want %q", reasons[0], tc.want)
			}
		})
	}
}

// TestGitRefusalOfAGitEntryLookupFails checks that a failed lookup
// in the folder that holds the walk root refuses the root.
func TestGitRefusalOfAGitEntryLookupFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache")
	mkdir(t, path)
	for _, name := range []string{".git", "HEAD"} {
		t.Run(name, func(t *testing.T) {
			saved := gitLstat
			gitLstat = func(dir, n string) (fs.FileInfo, error) {
				if n == name && dir == filepath.Dir(path) {
					return nil, &fs.PathError{Op: "lstat", Path: filepath.Join(dir, n), Err: syscall.EIO}
				}
				return saved(dir, n)
			}
			t.Cleanup(func() { gitLstat = saved })
			if got := GitRefusal(path); !strings.HasPrefix(got, "cannot check for Git repositories: cannot check "+name+":") {
				t.Errorf("refusal = %q", got)
			}
		})
	}
}

func writeFile(body string) func(*testing.T, string) {
	return func(t *testing.T, path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func symlinkTo(target string) func(*testing.T, string) {
	return func(t *testing.T, path string) {
		t.Helper()
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

// headBeside returns a func that makes a HEAD file at path,
// with a folder for each name in beside next to it.
func headBeside(beside ...string) func(*testing.T, string) {
	return func(t *testing.T, path string) {
		t.Helper()
		writeFile("ref: refs/heads/main\n")(t, path)
		for _, name := range beside {
			mkdir(t, filepath.Join(filepath.Dir(path), name))
		}
	}
}

// inWorkTree makes a folder at path beside a .git directory
// of a repository with a HEAD.
func inWorkTree(t *testing.T, path string) {
	t.Helper()
	git := filepath.Join(filepath.Dir(path), ".git")
	for _, d := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(git, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("ref: refs/heads/main\n")(t, filepath.Join(git, "HEAD"))
	mkdir(t, path)
}

// TestGitRefusalKeepsTheEntryThatTheLookupFinds checks that a keep name
// exempts the .git or HEAD that the lookup finds when it is that entry's
// exact spelling, and does not when it is another spelling of the name,
// on a case-insensitive volume and on a case-sensitive one,
// where .git and HEAD can be other entries than .GIT and head.
func TestGitRefusalKeepsTheEntryThatTheLookupFinds(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries []string // the Git entries in the cache, beside objects and refs
		keep    string
		// lookup maps the names that the lookup finds to entries;
		// without it, the lookup compares names without case.
		lookup map[string]string
		linked bool // the kept entry has another hard link in the cache
		want   string
	}{
		{"head kept as head", []string{"head"}, "head", nil, false, ""},
		{"HEAD kept as HEAD", []string{"HEAD"}, "HEAD", nil, false, ""},
		{"head kept as HEAD", []string{"head"}, "HEAD", nil, false, "is a Git directory"},
		{"HEAD kept as head", []string{"HEAD"}, "head", nil, false, "is a Git directory"},
		{".GIT kept as .GIT", []string{".GIT"}, ".GIT", nil, false, ""},
		{".git kept as .git", []string{".git"}, ".git", nil, false, ""},
		{".GIT kept as .git", []string{".GIT"}, ".git", nil, false, "is a Git repository"},
		{".git kept as .GIT", []string{".git"}, ".GIT", nil, false, "is a Git repository"},
		// On a case-sensitive volume, HEAD and head are two entries,
		// and the lookup of HEAD finds the one that is not kept.
		{"head kept beside HEAD", []string{"head", "HEAD-cs"}, "head", map[string]string{"HEAD": "HEAD-cs"}, false, "is a Git directory"},
		{".GIT kept beside .git", []string{".GIT", ".git-cs"}, ".GIT", map[string]string{".git": ".git-cs"}, false, "is a Git repository"},
		{"head kept with a hard link", []string{"head"}, "head", nil, true, "is a Git directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := t.TempDir()
			for _, d := range []string{"objects", "refs"} {
				mkdir(t, filepath.Join(cache, d))
			}
			for _, e := range tc.entries {
				if strings.HasPrefix(strings.ToLower(e), ".git") {
					mkdir(t, filepath.Join(cache, e))
				} else {
					writeFile("ref: refs/heads/main\n")(t, filepath.Join(cache, e))
				}
			}
			if tc.linked {
				if err := os.Link(filepath.Join(cache, tc.keep), filepath.Join(cache, "link")); err != nil {
					t.Fatal(err)
				}
			}
			if tc.lookup == nil {
				lookUpWithoutCase(t)
			} else {
				saved := gitLstat
				gitLstat = func(dir, name string) (fs.FileInfo, error) {
					if e, ok := tc.lookup[name]; ok && dir == cache {
						name = e
					}
					return os.Lstat(filepath.Join(dir, name))
				}
				t.Cleanup(func() { gitLstat = saved })
			}
			if got := GitRefusal(cache, tc.keep); got != tc.want {
				t.Errorf("GitRefusal(keep %q) = %q, want %q", tc.keep, got, tc.want)
			}
		})
	}
}

// TestGitRefusalKeptNameThatSharesAMarker checks that a kept entry that
// has the identity of an entry that the rule deletes, such as HEAD,
// does not exempt that entry, as a Linux bind mount of HEAD at a kept
// name, which adds no hard link, could make them.
func TestGitRefusalKeptNameThatSharesAMarker(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(map[bool]string{false: "distinct", true: "shared"}[shared], func(t *testing.T) {
			cache := t.TempDir()
			for _, name := range []string{"HEAD", "commondir", "keep"} {
				writeFile("x\n")(t, filepath.Join(cache, name))
			}
			if shared {
				// Each lookup of HEAD in the cache finds the kept file.
				saved := gitLstat
				gitLstat = func(dir, name string) (fs.FileInfo, error) {
					if dir == cache && name == "HEAD" {
						name = "keep"
					}
					return saved(dir, name)
				}
				t.Cleanup(func() { gitLstat = saved })
			}
			if got := GitRefusal(cache, "keep"); got != "is a Git directory" {
				t.Errorf("refusal = %q", got)
			}
		})
	}
}

// TestGitRefusalOfAGitEntryWithATrailingSlash checks that a walk root
// spelled with trailing separators is refused as the same root without
// them, including a .git symlink to a folder, which the trailing
// separator resolves.
func TestGitRefusalOfAGitEntryWithATrailingSlash(t *testing.T) {
	for _, tc := range []struct{ name, entry, suffix string }{
		{".git directory", ".git", "/"},
		{".git directory, two slashes", ".git", "//"},
		{".GIT directory", ".GIT", "/"},
		{".git symlink to a folder", ".git", "/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, tc.entry)
			if strings.Contains(tc.name, "symlink") {
				mkdir(t, filepath.Join(dir, "target"))
				symlinkTo(filepath.Join(dir, "target"))(t, path)
			} else {
				mkdir(t, path)
			}
			lookUpWithoutCase(t)
			const want = "contains a Git repository at .."
			if got := GitRefusal(path + tc.suffix); got != want {
				t.Errorf("GitRefusal = %q, want %q", got, want)
			}
			if _, reasons := GuardedSizes([]string{path + tc.suffix}, []bool{true}, nil); reasons[0] != want {
				t.Errorf("GuardedSizes reason = %q, want %q", reasons[0], want)
			}
		})
	}
}

// TestGitRefusalOfARootWithASymlinkAndDotDot checks that a walk root
// with .. after a symlink, which the file system resolves from the
// symlink's target and not from the folder that holds the symlink,
// is refused, so that the check does not answer for another path.
func TestGitRefusalOfARootWithASymlinkAndDotDot(t *testing.T) {
	dir := t.TempDir()
	base, target := filepath.Join(dir, "base"), filepath.Join(dir, "target")
	mkdir(t, base)
	mkdir(t, target)
	mkdir(t, filepath.Join(target, "sub"))
	writeFile("gitdir: /elsewhere\n")(t, filepath.Join(target, ".git"))
	mkdir(t, filepath.Join(target, "cache"))
	writeFile("gitdir: /elsewhere\n")(t, filepath.Join(target, "cache", ".git"))
	mkdir(t, filepath.Join(base, "cache"))
	symlinkTo(filepath.Join(target, "sub"))(t, filepath.Join(base, "link"))
	for _, entry := range []string{".git", "cache"} {
		path := filepath.Join(base, "link") + "/../" + entry
		t.Run(entry, func(t *testing.T) {
			const want = "cannot check for Git repositories: its path has .. after a folder name, which a symlink can lead elsewhere"
			if got := GitRefusal(path); got != want {
				t.Errorf("GitRefusal(%s) = %q", path, got)
			}
			if _, reasons := GuardedSizes([]string{path}, []bool{true}, nil); reasons[0] != want {
				t.Errorf("GuardedSizes(%s) reason = %q", path, reasons[0])
			}
		})
	}
}

func TestDotDotAfterName(t *testing.T) {
	for path, want := range map[string]bool{
		"/base/link/../cache": true,
		"base/link/..":        true,
		"a/./../b":            true,
		"/base/cache":         false,
		"../x":                false,
		"./../../x":           false,
		"/../x":               false,
		"/a/..b/c..":          false,
	} {
		if got := dotDotAfterName(path); got != want {
			t.Errorf("dotDotAfterName(%q) = %v, want %v", path, got, want)
		}
	}
}
