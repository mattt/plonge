package scan

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type inode struct{ dev, ino uint64 }

// DiskUsage returns the bytes that deleting dir and everything under it
// would free, as well as plonge can tell: allocated blocks,
// each hard-linked file once, and symlinks not followed.
// On macOS, a file that shares blocks with clones counts only the blocks
// that it does not share, unless every clone in its family is under dir.
// It leaves out the entries directly in dir that keep names.
func DiskUsage(dir string, keep ...string) int64 {
	n, _, _ := walkCache(dir, keep, true, false, nil)
	return n
}

// Sizes measures each directory with at most Workers walks at a time.
func Sizes(dirs []string) []int64 {
	sizes, _ := GuardedSizes(dirs, nil, nil)
	return sizes
}

// GuardedSizes measures each directory as Sizes does.
// For each directory whose guard is true, the same walk also looks for
// a Git repository, as GitRefusal describes, and returns the reason
// at the same index; the size of a refused directory is 0.
// A nil guard checks no directory.
// Each walk leaves out the entries directly in dirs[i] that keep[i] names;
// keep can be nil.
func GuardedSizes(dirs []string, guard []bool, keep [][]string) ([]int64, []string) {
	sizes := make([]int64, len(dirs))
	reasons := make([]string, len(dirs))
	parallel(len(dirs), func(i int) {
		g := guard != nil && guard[i]
		var k []string
		if keep != nil {
			k = keep[i]
		}
		sizes[i], reasons[i], _ = walkCache(dirs[i], k, true, g, nil)
		if reasons[i] != "" {
			sizes[i] = 0
		}
	})
	return sizes, reasons
}

// Measure sizes the candidates of each root and refuses the ones
// that hold a Git repository, in the same walk,
// or that hold an entry at a refuse_inside path.
// In a SwiftPM cache, it lets through the repositories that SwiftPM manages
// and can make again, as guardCache describes.
// It moves a refused candidate from Candidates to Refused,
// and returns one size slice per root, in the order of the remaining candidates.
func Measure(ctx context.Context, roots []Root) [][]int64 {
	type job struct{ root, cand int }
	var jobs []job
	for i, r := range roots {
		for j := range r.Candidates {
			jobs = append(jobs, job{i, j})
		}
	}
	bytes := make([]int64, len(jobs))
	reasons := make([]string, len(jobs))
	parallel(len(jobs), func(k int) {
		c := roots[jobs[k].root].Candidates[jobs[k].cand]
		if reasons[k] = insideRefusal(c); reasons[k] == "" {
			bytes[k], reasons[k] = guardCache(ctx, c, true)
		}
	})
	sizes := make([][]int64, len(roots))
	k := 0
	for i := range roots {
		r := &roots[i]
		var kept []Candidate
		for _, c := range r.Candidates {
			if reasons[k] != "" {
				r.Refused = append(r.Refused, Refusal{Path: c.Path, Project: r.Path, Rule: c.Rule, Reason: reasons[k]})
			} else {
				kept = append(kept, c)
				sizes[i] = append(sizes[i], bytes[k])
			}
			k++
		}
		r.Candidates = kept
	}
	return sizes
}

// GitRefusal walks dir and returns why it must not be deleted
// because it is or holds a Git repository, or "" when it does not.
// It refuses a .git entry of any type or a Git directory at any depth,
// and a directory that it cannot read, as walkCache describes.
// It does not look inside the entries directly in dir that keep names.
func GitRefusal(dir string, keep ...string) string {
	_, reason, _ := walkCache(dir, keep, false, true, nil)
	return reason
}

// insideRefusal returns why c must not be deleted because it holds an entry
// at one of its refuse_inside paths, or "" when it holds none.
// It does not follow symlinks to directories, and it refuses c
// when it cannot read a directory that a path passes through.
func insideRefusal(c Candidate) string {
	for _, p := range c.refuse {
		found, err := matchInside(c.Path, strings.Split(p, "/"))
		if err != nil {
			return "cannot check for " + p + ": " + err.Error()
		}
		if found != "" {
			return "contains " + found + ", which refuse_inside " + strconv.Quote(p) + " protects"
		}
	}
	return ""
}

// matchInside returns the first entry below dir, as a slash-separated path
// relative to dir, whose path elements match elems, or "" when none does.
func matchInside(dir string, elems []string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if ok, _ := filepath.Match(elems[0], e.Name()); !ok {
			continue
		}
		if len(elems) == 1 {
			return e.Name(), nil
		}
		if !e.IsDir() {
			continue
		}
		rest, err := matchInside(filepath.Join(dir, e.Name()), elems[1:])
		if err != nil || rest != "" {
			return e.Name() + "/" + rest, err
		}
	}
	return "", nil
}

// walkCache walks dir without following symlinks.
// It leaves out the entries directly in dir that keep names,
// which the caller does not delete.
// With measure, it adds up the bytes, as DiskUsage describes.
// With guard, it stops at the first Git repository and returns why dir
// must not be deleted: a .git entry of any type at any depth,
// a Git directory at any depth, which is HEAD beside objects and refs
// or beside a commondir or gitdir entry, as sharesGitDir describes,
// or a directory that it cannot read, which could hide either.
// It also refuses dir when its path has .. after a folder name,
// as dotDotAfterName describes.
// It finds .git and HEAD by lookup in each folder, as gitReason describes,
// and refuses dir when dir is itself such an entry, as rootGitReason describes.
// With a layout, it does not refuse the repositories that SwiftPM manages:
// a .git directory directly in a checkout, a Git directory directly
// in repositories, and, for a submodule in a checkout, a .git file
// and a Git directory in the checkout's .git/modules,
// unless a Git directory shares another one.
// It returns them so that the caller can check them with Git.
func walkCache(dir string, keep []string, measure, guard bool, layout *packageLayout) (int64, string, []managedRepo) {
	var t tally
	var reason string
	var repos []managedRepo
	if guard && dotDotAfterName(dir) {
		return 0, "cannot check for Git repositories: its path has .. after a folder name, which a symlink can lead elsewhere", nil
	}
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if guard {
				reason = "cannot check for Git repositories: " + err.Error()
				return fs.SkipAll
			}
			if d != nil && d.IsDir() && path != dir {
				return fs.SkipDir
			}
			return nil
		}
		if guard && path == dir {
			if r := rootGitReason(dir, layout, &repos); r != "" {
				reason = r
				return fs.SkipAll
			}
		}
		if len(keep) > 0 && path != dir && filepath.Dir(path) == filepath.Clean(dir) && slices.Contains(keep, d.Name()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if guard && d.IsDir() {
			// The entries in dir that keep names stay, so they are not checked.
			var kept []string
			var counts func(fs.FileInfo) bool
			if path == dir {
				kept = keptNames(dir, keep)
				if len(kept) > 0 {
					counts = func(found fs.FileInfo) bool { return !keptEntry(dir, found, kept) }
				}
			}
			if r := gitReason(dir, path, kept, counts, layout, &repos); r != "" {
				reason = r
				return fs.SkipAll
			}
		}
		if measure {
			t.add(path, d)
		}
		return nil
	})
	return t.sum(), reason, repos
}

// fileSize is what deleting one file would free, as entrySize measures it.
type fileSize struct {
	bytes  int64 // the bytes that only this file uses
	id     inode
	linked bool // the file has more than one hard link
	// clones is the number of files in the file's clone family,
	// itself included, and shared is the bytes that they share.
	// clones is 0 when the file shares no blocks that plonge can count.
	family cloneFamily
	clones uint32
	shared int64
}

// cloneFamily identifies files that are clones of one another.
type cloneFamily struct{ dev, id uint64 }

type family struct {
	found, clones uint32
	shared        int64
}

// tally adds up the sizes of the files in one walk.
// It counts a hard-linked file once, and the blocks that a clone family
// shares once, when the walk finds every file in the family.
type tally struct {
	total    int64
	seen     map[inode]bool
	families map[cloneFamily]*family
}

func (t *tally) add(path string, d fs.DirEntry) {
	f, ok := entrySize(path, d)
	if !ok {
		return
	}
	if f.linked {
		if t.seen[f.id] {
			return
		}
		if t.seen == nil {
			t.seen = map[inode]bool{}
		}
		t.seen[f.id] = true
	}
	t.total += f.bytes
	if f.clones < 2 || f.shared <= 0 {
		return
	}
	if t.families == nil {
		t.families = map[cloneFamily]*family{}
	}
	fam := t.families[f.family]
	if fam == nil {
		fam = &family{clones: f.clones}
		t.families[f.family] = fam
	}
	fam.found++
	fam.shared = max(fam.shared, f.shared)
}

// sum returns the total, with the shared blocks of each clone family
// whose files are all in the walk.
func (t *tally) sum() int64 {
	n := t.total
	for _, fam := range t.families {
		if fam.found >= fam.clones {
			n += fam.shared
		}
	}
	return n
}

// statSize measures a file from its lstat information.
func statSize(d fs.DirEntry) (fileSize, bool) {
	info, err := d.Info()
	if err != nil {
		return fileSize{}, false
	}
	bytes, id, linked := allocated(info)
	return fileSize{bytes: bytes, id: id, linked: linked}, true
}

// gitReason returns why the folder at path makes dir a Git repository
// or one that holds a Git repository, or "" when it does not.
// It looks up .git and HEAD through the folder with gitLstat,
// so that the file system's own name matching decides:
// on a case-insensitive volume, a folder named .GIT is a .git folder,
// and a file named head is a HEAD file, as Git reads them.
// It does not look up the names in keep.
// When counts is not nil, a .git or HEAD that the lookup finds
// counts only when counts reports true for its status.
// It adds to repos the repositories that it lets through for layout.
func gitReason(dir, path string, keep []string, counts func(fs.FileInfo) bool, layout *packageLayout, repos *[]managedRepo) string {
	lstat := func(name string) (fs.FileInfo, error) { return gitLstat(path, name) }
	if !slices.Contains(keep, ".git") {
		info, err := lstat(".git")
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return "cannot check for Git repositories: cannot check .git: " + err.Error()
		case counts != nil && !counts(info):
			// The caller does not count this entry; look for HEAD.
		// A .git file or symlink can point at a repository outside the cache.
		case info.IsDir() && layout.isCheckout(path):
			*repos = append(*repos, managedRepo{path: path, kind: checkoutRepo})
		// A submodule's .git file names a Git directory in its checkout.
		// checkManaged refuses the file unless it is part of a submodule
		// that passes its checks.
		case info.Mode().IsRegular() && layout.checkoutOf(path) != "":
			*repos = append(*repos, managedRepo{path: path, kind: submoduleTree})
		default:
			return repoReason(dir, path, "a Git repository")
		}
	}
	if slices.Contains(keep, "HEAD") {
		return ""
	}
	head, err := lstat("HEAD")
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		return "cannot check for Git repositories: cannot check HEAD: " + err.Error()
	}
	if head.IsDir() || counts != nil && !counts(head) {
		return ""
	}
	shares, full, err := gitDirLayout(lstat)
	if err != nil {
		return "cannot check for Git repositories: " + err.Error()
	}
	// A Git directory that shares another one's objects and refs,
	// such as a linked worktree's, may have neither of its own.
	// SwiftPM makes no such directory, so the walk never lets one through.
	if shares {
		return repoReason(dir, path, "a Git directory")
	}
	if full {
		// The walk reaches a checkout's .git directory only after
		// it has let the checkout through.
		if filepath.Base(path) == ".git" && layout.isCheckout(filepath.Dir(path)) {
			return ""
		}
		if layout.isMirror(path) {
			*repos = append(*repos, managedRepo{path: path, kind: mirrorRepo})
			return ""
		}
		// Git keeps a submodule's Git directory in .git/modules.
		if co := layout.checkoutOf(path); co != "" && Inside(path, filepath.Join(co, ".git", "modules")) {
			*repos = append(*repos, managedRepo{path: path, kind: submoduleDir})
			return ""
		}
		return repoReason(dir, path, "a Git directory")
	}
	return ""
}

// dotDotAfterName reports whether path has a .. component after
// a folder name, as in link/.., which the file system resolves
// from the folder that a symlink names, but which the walk and its
// lookups remove as text, so that they would check another path.
// A .. at the start of a relative path is not removed, so it is allowed.
func dotDotAfterName(path string) bool {
	named := false
	for c := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		switch c {
		case "", ".":
		case "..":
			if named {
				return true
			}
		default:
			named = true
		}
	}
	return false
}

// rootGitReason returns why dir, the root of a walk,
// is itself a Git entry that gitReason refuses in the folder that holds dir:
// that folder's .git entry of any type, or a HEAD that is not a directory
// in a Git directory. It looks up .git and HEAD in that folder
// and compares what it finds with dir by device and inode,
// so that the file system's own name matching decides,
// as gitReason describes; a name such as .GIT or head counts.
// It refuses dir when it cannot read dir's status or a lookup fails.
// It reads dir without its trailing separators, because they would
// make the folder that holds dir dir itself and resolve a symlink.
func rootGitReason(dir string, layout *packageLayout, repos *[]managedRepo) string {
	sep := string(filepath.Separator)
	root := strings.TrimRight(dir, sep)
	if root == "" {
		root = sep
	}
	parent := filepath.Dir(root)
	if parent == root {
		return ""
	}
	info, err := os.Lstat(root)
	if err != nil {
		return "cannot check for Git repositories: " + err.Error()
	}
	return gitReason(dir, parent, nil, func(found fs.FileInfo) bool { return os.SameFile(found, info) }, layout, repos)
}

// keptNames returns the names in keep that an entry in dir has exactly.
// The caller keeps only those entries, so on a case-insensitive volume
// a head file beside a keep name of HEAD is still checked.
// When dir cannot be read, it returns none, so that every name is checked.
func keptNames(dir string, keep []string) []string {
	if len(keep) == 0 {
		return nil
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var kept []string
	for _, e := range ents {
		if slices.Contains(keep, e.Name()) {
			kept = append(kept, e.Name())
		}
	}
	return kept
}

// keptEntry reports whether found, the status of an entry that a lookup
// in dir found, is the entry of one of the names in kept, which the caller
// keeps, by device and inode, so that a .git or HEAD that keep_names lists
// by its own spelling, such as head, does not refuse dir.
// It is not when another entry in dir, which the caller deletes,
// has the same device and inode, as a bind mount of HEAD at a kept name
// could, because the lookup could have found that entry,
// or when dir cannot be read, or one of its entries looked up.
// A file with more than one hard link is not either, because another name
// in dir can be a link to it.
func keptEntry(dir string, found fs.FileInfo, kept []string) bool {
	if _, _, linked := allocated(found); linked {
		return false
	}
	if !slices.ContainsFunc(kept, func(name string) bool {
		info, err := gitLstat(dir, name)
		return err == nil && os.SameFile(info, found)
	}) {
		return false
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		if slices.Contains(kept, e.Name()) {
			continue
		}
		info, err := gitLstat(dir, e.Name())
		if err != nil || os.SameFile(info, found) {
			return false
		}
	}
	return true
}

// gitLstat looks up name in the folder at dir for gitReason.
// A test replaces it to make a lookup fail
// or to act as a case-insensitive volume.
var gitLstat = func(dir, name string) (fs.FileInfo, error) {
	return os.Lstat(filepath.Join(dir, name))
}

// gitDirLayout reports whether a directory that holds a HEAD
// that is not a directory, whose other entries lstat reads by name,
// is a Git directory: one with a commondir or gitdir entry of any type
// (shares), or with objects and refs directories (full).
// It returns an error when lstat fails for a reason other than
// a missing entry, because the entry could make it a Git directory.
// Git's repository layout documentation (gitrepository-layout, Git 2.56.0)
// says that commondir names the repository that holds the objects and refs
// that a Git directory lacks, and that gitdir in a linked worktree's
// Git directory names the worktree's .git file.
func gitDirLayout(lstat func(name string) (fs.FileInfo, error)) (shares, full bool, err error) {
	found := map[string]fs.FileInfo{}
	for _, name := range []string{"commondir", "gitdir", "objects", "refs"} {
		info, err := lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, false, fmt.Errorf("cannot check %s: %w", name, err)
		}
		found[name] = info
	}
	shares = found["commondir"] != nil || found["gitdir"] != nil
	full = found["objects"] != nil && found["objects"].IsDir() && found["refs"] != nil && found["refs"].IsDir()
	return shares, full, nil
}

// sharesGitDir reports whether gitDir has a commondir or gitdir entry
// of any type, as gitDirLayout describes.
func sharesGitDir(gitDir string) bool {
	return exists(filepath.Join(gitDir, "commondir")) || exists(filepath.Join(gitDir, "gitdir"))
}

// IsGitDir reports whether a directory, whose entries lstat reads by name,
// is a Git directory, by the layout that the walk for Git repositories
// refuses, such as a bare repository: a HEAD that is not a directory,
// as gitDirLayout describes.
// lstat can read through an open directory, such as os.Root.Lstat.
// It returns an error when lstat fails for a reason other than
// a missing entry.
func IsGitDir(lstat func(name string) (fs.FileInfo, error)) (bool, error) {
	head, err := lstat("HEAD")
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cannot check HEAD: %w", err)
	}
	if head.IsDir() {
		return false, nil
	}
	shares, full, err := gitDirLayout(lstat)
	return shares || full, err
}

func repoReason(dir, repo, what string) string {
	if repo == dir {
		return "is " + what
	}
	rel, err := filepath.Rel(dir, repo)
	if err != nil {
		rel = repo
	}
	return "contains " + what + " at " + filepath.ToSlash(rel)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func isDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}
