package global

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mattt/plonge/internal/procs"
	"github.com/mattt/plonge/internal/scan"
)

// Claude Code keeps a folder for each session in the temporary directory,
// at claude-<uid>/<project>/<session>, where <session> is a UUID,
// and does not remove it. In the folder claude-<uid> of the current user,
// the tmpdir rule selects a stale session folder in place of the whole folder.
// When a session folder does not pass the checks,
// the rule selects the stale entries in its scratchpad folder instead.
// The rule leaves everything else in claude-<uid> alone.

// claudeName is the name of the folder in which Claude Code keeps
// the session folders of the current user.
func claudeName() string {
	return "claude-" + strconv.Itoa(os.Getuid())
}

// claudeFolder matches the name of the claude-<uid> folder of any user,
// in any case, because on a case-insensitive file system
// a name such as CLAUDE-501 names the folder claude-501.
var claudeFolder = regexp.MustCompile(`(?i)^claude-[0-9]+$`)

// sessionName matches the name of a Claude Code session folder,
// a UUID in lowercase.
var sessionName = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// claudeScratchpad is the folder in a session folder
// whose entries the rule selects when the session folder does not pass.
const claudeScratchpad = "scratchpad"

// tmpShape reports whether rel, a slash-separated path
// in the temporary directory, has the shape of an entry that the rule selects:
// a name directly in the directory other than a claude-<uid> folder
// of any user, a session folder claude-<uid>/<project>/<session>
// of the current user, or an entry in a session's scratchpad.
func tmpShape(rel string) bool {
	parts := strings.Split(rel, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return false
		}
	}
	switch len(parts) {
	case 1:
		return !claudeFolder.MatchString(parts[0])
	case 3:
		return parts[0] == claudeName() && sessionName.MatchString(parts[2])
	case 5:
		return parts[0] == claudeName() && sessionName.MatchString(parts[2]) && parts[3] == claudeScratchpad
	}
	return false
}

// tmpCandidate is an entry that the rule checks.
type tmpCandidate struct {
	// rel is the slash-separated path of the entry in the temporary directory.
	rel  string
	path string
	// recent is true for a session folder that changed in the period,
	// which the rule does not check.
	recent bool
	// session is true for a session folder, whose scratchpad entries
	// the rule checks when the session folder does not pass.
	session bool
}

// tmpRefusal is an entry that the rule keeps, with the reason,
// although it would select it or the entries in it.
type tmpRefusal struct {
	path, reason string
}

// tmpChain holds the folders from the temporary directory
// to a folder in it open, each opened through the one before it.
type tmpChain struct {
	t     *tmpDir
	paths []string
	roots []*os.Root
	ids   []fileID
}

// dir returns the last open folder.
func (c *tmpChain) dir() *os.Root {
	if len(c.roots) == 0 {
		return c.t.root
	}
	return c.roots[len(c.roots)-1]
}

// path returns the path of the last open folder.
func (c *tmpChain) path() string {
	if len(c.paths) == 0 {
		return c.t.path
	}
	return c.paths[len(c.paths)-1]
}

// unchanged reports whether the path of each folder in c,
// and of the temporary directory, still names the folder that c has open.
// The check goes from the temporary directory down,
// so a folder that became a symlink fails it.
func (c *tmpChain) unchanged() bool {
	if !c.t.unchanged() {
		return false
	}
	for i, p := range c.paths {
		info, err := os.Lstat(p)
		if err != nil {
			return false
		}
		if id, ok := identity(info); !ok || id != c.ids[i] {
			return false
		}
	}
	return true
}

func (c *tmpChain) Close() {
	for i := len(c.roots) - 1; i >= 0; i-- {
		c.roots[i].Close()
	}
}

// openChain opens each folder on rel, a slash-separated path in root,
// or none when rel is ".". It refuses a folder on the way that is a symlink
// or not a folder, belongs to another user, is on another file system
// or is a mount point, or is protected by macOS,
// and stops at a folder that is another location that the rule keeps
// apart from root, so that it never reads or deletes in that location.
// The error wraps fs.ErrNotExist when a folder on the way does not exist.
func (r Runner) openChain(root *tmpRoot, rel string) (*tmpChain, error) {
	t := root.tmpDir
	c := &tmpChain{t: t}
	if rel == "." {
		return c, nil
	}
	parts := strings.Split(rel, "/")
	dir, p := t.root, t.path
	for i, name := range parts {
		p = filepath.Join(p, name)
		folder := strings.Join(parts[:i+1], "/")
		info, err := dir.Lstat(name)
		if err != nil {
			c.Close()
			return nil, fmt.Errorf("cannot check its folder %s: %w", folder, err)
		}
		if reason := r.tmpFolderRefusal(info, p, t.id.dev, root.mounts); reason != "" {
			c.Close()
			return nil, fmt.Errorf("its folder %s %s", folder, reason)
		}
		id, ok := identity(info)
		if !ok {
			c.Close()
			return nil, fmt.Errorf("cannot read the identity of its folder %s", folder)
		}
		if loc, ok := root.location(id); ok {
			c.Close()
			return nil, fmt.Errorf("its folder %s is %s", folder, r.describe(loc))
		}
		child, err := openChild(dir, name, id)
		if err != nil {
			c.Close()
			return nil, fmt.Errorf("cannot open its folder %s: %w", folder, err)
		}
		c.paths = append(c.paths, p)
		c.roots = append(c.roots, child)
		c.ids = append(c.ids, id)
		dir = child
	}
	return c, nil
}

// tmpFolderRefusal returns why the rule must not go into the folder
// at path, which info describes, or "" when it may.
// dev is the device of the temporary directory.
func (r Runner) tmpFolderRefusal(info fs.FileInfo, path string, dev uint64, mounts map[string]bool) string {
	if info.Mode()&fs.ModeSymlink != 0 {
		return "is a symlink"
	}
	if !info.IsDir() {
		return "is not a folder"
	}
	st, ok := r.stat(info)
	switch {
	case !ok:
		return "has a status that plonge cannot read"
	case st.uid != uint32(os.Getuid()):
		return "belongs to another user"
	case st.id.dev != dev:
		return "is on another file system"
	case mounts[path]:
		return "is a mount point"
	case st.noUnlink:
		return "is protected by macOS (sunlnk)"
	}
	return ""
}

// changedSince reports whether the file that info describes
// changed after cutoff. It is false when its status cannot be read,
// so that the rule checks the file and reports the reason.
func (r Runner) changedSince(info fs.FileInfo, cutoff time.Time) bool {
	st, ok := r.stat(info)
	return ok && lastChange(info, st).After(cutoff)
}

// claudeSessions returns the session folders in the folder name of root,
// and counts the ones that changed in the period.
// It returns an error when the rule must not go into name or cannot read it.
// It adds to refused a project folder that it cannot read.
func (r Runner) claudeSessions(root *tmpRoot, name string, cutoff time.Time, refused *[]tmpRefusal) (sessions []tmpCandidate, recent int, err error) {
	top, err := r.openChain(root, name)
	if err != nil {
		return nil, 0, err
	}
	defer top.Close()
	projects, err := readNames(top.dir())
	if err != nil {
		return nil, 0, fmt.Errorf("cannot read its folder %s: %w", name, err)
	}
	for _, project := range projects {
		path := filepath.Join(top.path(), project)
		info, err := top.dir().Lstat(project)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			*refused = append(*refused, tmpRefusal{path, "cannot check: " + err.Error()})
			continue
		}
		// Only a folder has the shape of a project folder.
		if !info.IsDir() {
			continue
		}
		found, n, err := r.projectSessions(root, name+"/"+project, cutoff)
		if err != nil {
			*refused = append(*refused, tmpRefusal{path, err.Error()})
		}
		sessions = append(sessions, found...)
		recent += n
	}
	return sessions, recent, nil
}

// projectSessions returns the session folders in the project folder at rel
// in root, and counts the ones that changed in the period.
// It returns an error when it cannot go into rel or read a session folder.
func (r Runner) projectSessions(root *tmpRoot, rel string, cutoff time.Time) (sessions []tmpCandidate, recent int, err error) {
	project, err := r.openChain(root, rel)
	if err != nil {
		return nil, 0, err
	}
	defer project.Close()
	names, err := readNames(project.dir())
	if err != nil {
		return nil, 0, fmt.Errorf("cannot read: %w", err)
	}
	var errs []error
	for _, name := range names {
		if !sessionName.MatchString(name) {
			continue
		}
		info, err := project.dir().Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("cannot check %s: %w", name, err))
			continue
		}
		// Only a folder has the shape of a session folder.
		if !info.IsDir() {
			continue
		}
		c := tmpCandidate{rel: rel + "/" + name, path: filepath.Join(project.path(), name), session: true}
		if r.changedSince(info, cutoff) {
			c.recent = true
			recent++
		}
		sessions = append(sessions, c)
	}
	return sessions, recent, errors.Join(errs...)
}

// scratchEntries returns the entries in the scratchpad of the session
// folder at rel in root that did not change in the period,
// and counts the ones that did.
// It returns an error when the scratchpad exists and the rule
// cannot go into it or read it.
func (r Runner) scratchEntries(root *tmpRoot, rel string, cutoff time.Time) (stale []tmpCandidate, recent int, err error) {
	rel += "/" + claudeScratchpad
	dir, err := r.openChain(root, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer dir.Close()
	names, err := readNames(dir.dir())
	if err != nil {
		return nil, 0, fmt.Errorf("cannot read its folder %s: %w", rel, err)
	}
	for _, name := range names {
		info, err := dir.dir().Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil && r.changedSince(info, cutoff) {
			recent++
			continue
		}
		stale = append(stale, tmpCandidate{rel: rel + "/" + name, path: filepath.Join(dir.path(), name)})
	}
	return stale, recent, nil
}

// tmpCheckEntry opens the folders that hold the entry at rel in root,
// and checks the entry and everything in it, as tmpCheck does,
// and that a session folder is a folder.
// It also refuses an entry in a Git repository or a Git directory,
// as gitRefusal describes.
// It returns the open folders, which the caller must close,
// or why plonge must not delete the entry.
// gone is true when the entry or a folder that holds it no longer exists.
func (r Runner) tmpCheckEntry(root *tmpRoot, rel string, cutoff time.Time, ids map[string]fileID) (c *tmpChain, reason string, gone bool) {
	c, err := r.openChain(root, path.Dir(rel))
	if err != nil {
		return nil, err.Error(), errors.Is(err, fs.ErrNotExist)
	}
	name := path.Base(rel)
	if _, err := c.dir().Lstat(name); errors.Is(err, fs.ErrNotExist) {
		c.Close()
		return nil, "", true
	}
	reason = c.gitRefusal(r)
	if reason == "" {
		pol := r.tmpPolicy(root.tmpDir, rel, cutoff, root.mounts)
		pol.folder = strings.Count(rel, "/") == 2
		reason = r.tmpCheck(c.dir(), name, "", pol, ids)
	}
	if reason != "" {
		c.Close()
		return nil, reason, false
	}
	return c, "", false
}

// tmpReadNames reads the names in an open folder for namesRefusal.
// A test replaces it to change a name.
var tmpReadNames = readNames

// namesRefusal returns why rel, the slash-separated path of the entry
// in the folder that c has open last, no longer names that entry
// and the folders that c holds by their exact names on disk,
// as after a case-only rename on a case-insensitive file system,
// or "" when it does. It reads each name through the open folder
// that holds it, and refuses when it cannot.
func (c *tmpChain) namesRefusal(rel string) string {
	parts := strings.Split(rel, "/")
	dirs := append([]*os.Root{c.t.root}, c.roots...)
	if len(dirs) != len(parts) {
		return "cannot check the names of its folders"
	}
	for i, name := range parts {
		what := "it"
		if i < len(parts)-1 {
			what = "its folder " + strings.Join(parts[:i+1], "/")
		}
		names, err := tmpReadNames(dirs[i])
		if err != nil {
			return "cannot check the name of " + what + ": " + err.Error()
		}
		if !slices.Contains(names, name) {
			return what + " no longer has that exact name on disk"
		}
	}
	return ""
}

// rootLstat reads an entry through an open folder for gitRefusal.
// A test replaces it to make a lookup fail.
var rootLstat = (*os.Root).Lstat

// gitRefusal returns why the entries in c's last folder are
// in a Git repository, because a folder in c holds a .git entry
// of any type or is a Git directory, such as a bare repository,
// as scan.IsGitDir reports, or "" when none is.
// It refuses when a lookup fails for a reason other than a missing entry.
// The temporary directory itself is checked before the rule runs.
func (c *tmpChain) gitRefusal(r Runner) string {
	for i, dir := range c.roots {
		where := r.tilde(c.paths[i])
		lstat := func(name string) (fs.FileInfo, error) { return rootLstat(dir, name) }
		_, err := lstat(".git")
		if err == nil {
			return "is in the Git repository at " + where
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "cannot check " + where + " for a Git repository: " + err.Error()
		}
		gitDir, err := scan.IsGitDir(lstat)
		if err != nil {
			return "cannot check " + where + " for a Git repository: " + err.Error()
		}
		if gitDir {
			return "is in the Git directory at " + where
		}
	}
	return ""
}

// tmpRoot is a directory in which the tmpdir rule selects entries:
// the temporary directory, or the second directory, ClaudeTmpDir,
// in which the rule reads only the current user's claude-<uid> folder.
type tmpRoot struct {
	*tmpDir
	mounts map[string]bool
	// aliases are the paths that name the directory before plonge
	// resolves them: the path that $TMPDIR names, and Claude Code's
	// directory when it is the same directory.
	aliases []string
	// name names the directory in a refusal.
	name string
	// claudeOnly is true for the second directory.
	claudeOnly bool
	// noClaude, when it is not "", is why the rule must not go into
	// claude-<uid> in this directory: Claude Code's directory is this one
	// and failed its target check, or plonge cannot tell which it is.
	noClaude string
	// locations are the other locations that the rule keeps apart
	// from this directory, and reserved maps the device and inode
	// of each of them, and of each folder above it, to the location.
	// The rule must not delete an entry that is one of them,
	// because it would delete files there that the rule does not select.
	locations []tmpLocation
	reserved  map[fileID]tmpLocation
	// reserveErr is why plonge could not reserve a location, or "".
	reserveErr string
	// claude is Claude Code's directory as claudeLocation found it,
	// for the temporary directory, which checks it again before removal.
	claude claudeLoc
	// snap, used, unders, ids, and targets cache what inUse finds
	// in a snapshot.
	snap    *procs.Snapshot
	used    []string
	unders  []string
	ids     map[string]fileID
	targets map[string]fileID
}

// tmpLocation is a directory that the rule keeps apart from a root.
type tmpLocation struct {
	path string
	id   fileID
	// read is true when the rule reads the location as a root.
	read bool
}

// describe names loc in a refusal.
func (r Runner) describe(loc tmpLocation) string {
	if loc.read {
		return r.tilde(loc.path) + ", which the rule also reads"
	}
	return r.tilde(loc.path) + ", which the rule reserves for Claude Code"
}

// location returns the location that the folder with identity id is.
func (root *tmpRoot) location(id fileID) (tmpLocation, bool) {
	for _, loc := range root.locations {
		if loc.id == id {
			return loc, true
		}
	}
	return tmpLocation{}, false
}

// reserve keeps loc apart from root: it records the identity of loc
// and of each folder above it. It sets reserveErr when it cannot read
// one of them, or when loc no longer has its identity.
func (root *tmpRoot) reserve(loc tmpLocation) {
	root.locations = append(root.locations, loc)
	if root.reserved == nil {
		root.reserved = map[fileID]tmpLocation{}
	}
	for dir := loc.path; ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err != nil {
			root.reserveErr = "cannot check whether it holds " + loc.path + ": " + err.Error()
			return
		}
		id, ok := identity(info)
		if !ok {
			root.reserveErr = "cannot check whether it holds " + loc.path
			return
		}
		if dir == loc.path && id != loc.id {
			root.reserveErr = "cannot check whether it holds " + loc.path + ", which changed while plonge checked it"
			return
		}
		if _, seen := root.reserved[id]; !seen {
			root.reserved[id] = loc
		}
		if dir == filepath.Dir(dir) {
			return
		}
	}
}

// reservedRefusal returns why the rule must not delete the entry of root
// with identity id, because it is or holds another location
// that the rule keeps apart from root, or "" when it may.
func (r Runner) reservedRefusal(root *tmpRoot, id fileID) string {
	if root.reserveErr != "" {
		return root.reserveErr
	}
	loc, ok := root.reserved[id]
	if !ok {
		return ""
	}
	if loc.id == id {
		return "is " + r.describe(loc)
	}
	return "holds " + r.describe(loc)
}

// fits reports whether rel, a slash-separated path in root,
// has the shape of an entry that the rule selects there.
func (root *tmpRoot) fits(rel string) bool {
	nested := strings.Contains(rel, "/")
	return tmpShape(rel) && (!root.claudeOnly || nested) && (root.noClaude == "" || !nested)
}

// spellings returns path, the entry at rel in root, and the same entry
// under each path that names root before plonge resolves it,
// because a command line can name any of them.
func (root *tmpRoot) spellings(rel, path string) []string {
	out := []string{path}
	for _, a := range root.aliases {
		if p := filepath.Join(a, filepath.FromSlash(rel)); !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// heads returns the paths that name root: its resolved path and its aliases.
func (root *tmpRoot) heads() []string {
	return append([]string{root.path}, root.aliases...)
}

// prefixLen returns the byte length of the part of p, an absolute
// clean path, that names the folder h, when p is below h by whole path
// components compared without case, or -1 when it is not.
// The length is that of p's own components, because two spellings
// that compare equal without case can differ in length,
// as s and the long s (ſ) do.
func prefixLen(p, h string) int {
	sep := string(filepath.Separator)
	hc := strings.Split(strings.TrimPrefix(h, sep), sep)
	pc := strings.Split(strings.TrimPrefix(p, sep), sep)
	if len(pc) <= len(hc) || !foldEqual(pc[:len(hc)], hc) {
		return -1
	}
	return len(sep + strings.Join(pc[:len(hc)], sep))
}

// under reports whether p is below a head of root, as prefixLen compares them.
func (root *tmpRoot) under(p string) bool {
	return slices.ContainsFunc(root.heads(), func(h string) bool { return prefixLen(p, h) >= 0 })
}

// inUse returns why a process in snap uses the entry at rel and path
// in root, whose identity is id, or "" when none does.
// A process uses the entry when it uses a path at or below one of the
// entry's spellings, or a path whose folder at the entry's depth below
// any spelling of root, compared without case, is the entry by identity,
// because a case-insensitive file system finds one folder
// under several spellings. It tries each spelling of root that the path
// is below, because one spelling can be inside another, as a symlink
// in root to root itself is.
// When the identity of such a folder cannot be read for any reason,
// and its components below root match rel without case,
// the entry counts as in use, because the folder could be the entry.
// A process with a File of UseUnder uses every path below its folder,
// so when that folder is above the entry's depth, the entry is in use
// when the folder is the entry's ancestor at the folder's depth,
// by the identity of the folders that they name through symlinks,
// as a symlink that names root does, or, when an identity cannot be read,
// by components that match without case. Such a folder can be
// at or below a spelling of root, or above one.
func (r Runner) inUse(snap *procs.Snapshot, root *tmpRoot, rel, path string, id fileID) string {
	spellings := root.spellings(rel, path)
	want := strings.Split(rel, "/")
	sep := string(filepath.Separator)
	for _, p := range root.usedPaths(snap) {
		for _, h := range root.heads() {
			n := prefixLen(p, h)
			if n < 0 {
				continue
			}
			parts := strings.SplitN(p[n+1:], sep, len(want)+1)
			if len(parts) < len(want) {
				continue
			}
			at := p[:n+1] + strings.Join(parts[:len(want)], sep)
			if slices.Contains(spellings, at) {
				continue
			}
			got, err := root.identityAt(at)
			switch {
			case err == nil && got == id:
				spellings = append(spellings, at)
			case err != nil && foldEqual(parts[:len(want)], want):
				spellings = append(spellings, at)
			}
		}
	}
	for _, u := range root.underFolders(snap) {
		for _, h := range root.heads() {
			// at spells the entry below u, ancestor is the folder that u
			// must be for at to name the entry, and match is whether
			// their names match without case.
			var at, ancestor string
			var match bool
			if parts, ok := foldBelow(u, h); ok {
				if len(parts) >= len(want) {
					continue
				}
				at = filepath.Join(append([]string{u}, want[len(parts):]...)...)
				ancestor = filepath.Join(append([]string{root.path}, want[:len(parts)]...)...)
				match = foldEqual(parts, want[:len(parts)])
			} else if up, ok := foldBelow(h, u); ok {
				at = filepath.Join(append(append([]string{u}, up...), want...)...)
				ancestor = h
				for range up {
					ancestor = filepath.Dir(ancestor)
				}
				match = true
			} else {
				continue
			}
			if slices.Contains(spellings, at) {
				continue
			}
			// Compare the folders that u and ancestor name,
			// because either can be a symlink, such as one that names root.
			got, err := root.targetAt(u)
			var anc fileID
			if err == nil {
				anc, err = root.targetAt(ancestor)
			}
			if err == nil && got == anc || err != nil && match {
				spellings = append(spellings, at)
			}
		}
	}
	used := snap.Find(spellings)
	for _, p := range spellings {
		if ms := used[filepath.Clean(p)]; len(ms) > 0 {
			return procs.Reason(p, ms)
		}
	}
	return ""
}

// usedPaths returns the paths that processes in snap use below root,
// by any of its heads compared without case.
func (root *tmpRoot) usedPaths(snap *procs.Snapshot) []string {
	if root.snap == snap {
		return root.used
	}
	root.snap, root.used, root.unders = snap, nil, nil
	root.ids, root.targets = map[string]fileID{}, map[string]fileID{}
	for _, proc := range snap.Processes {
		for _, f := range proc.Files {
			if !filepath.IsAbs(f.Path) {
				continue
			}
			p := filepath.Clean(f.Path)
			if root.under(p) && !slices.Contains(root.used, p) {
				root.used = append(root.used, p)
			}
			if f.Use == procs.UseUnder && !slices.Contains(root.unders, p) && slices.ContainsFunc(root.heads(), func(h string) bool {
				_, below := foldBelow(p, h)
				_, above := foldBelow(h, p)
				return below || above
			}) {
				root.unders = append(root.unders, p)
			}
		}
	}
	return root.used
}

// underFolders returns the folders of the Files with UseUnder in snap
// that are at, below, or above a head of root, as foldBelow compares them.
func (root *tmpRoot) underFolders(snap *procs.Snapshot) []string {
	root.usedPaths(snap)
	return root.unders
}

// foldBelow returns the components of p, an absolute clean path,
// below the folder h, when p is h or below it by whole path components
// compared without case.
func foldBelow(p, h string) ([]string, bool) {
	sep := string(filepath.Separator)
	hc := strings.Split(strings.TrimPrefix(h, sep), sep)
	pc := strings.Split(strings.TrimPrefix(p, sep), sep)
	if p == sep {
		pc = nil
	}
	if h == sep {
		hc = nil
	}
	if len(pc) < len(hc) || !foldEqual(pc[:len(hc)], hc) {
		return nil, false
	}
	return pc[len(hc):], true
}

// foldEqual reports whether a and b hold the same names, compared without case.
func foldEqual(a, b []string) bool {
	return slices.EqualFunc(a, b, strings.EqualFold)
}

// identityLstat reads a file's status for identityAt.
// A test replaces it to make a lookup fail.
var identityLstat = os.Lstat

// identityAt returns the identity of the file at p, once per snapshot.
func (root *tmpRoot) identityAt(p string) (fileID, error) {
	if id, ok := root.ids[p]; ok {
		return id, nil
	}
	info, err := identityLstat(p)
	if err != nil {
		return fileID{}, err
	}
	id, ok := identity(info)
	if !ok {
		return fileID{}, errors.New("cannot read the identity of " + p)
	}
	root.ids[p] = id
	return id, nil
}

// identityStat reads the status of the file that a path names
// for targetAt. A test replaces it to make a lookup fail.
var identityStat = os.Stat

// targetAt returns the identity of the file that p names,
// following a symlink, once per snapshot.
func (root *tmpRoot) targetAt(p string) (fileID, error) {
	if id, ok := root.targets[p]; ok {
		return id, nil
	}
	info, err := identityStat(p)
	if err != nil {
		return fileID{}, err
	}
	id, ok := identity(info)
	if !ok {
		return fileID{}, errors.New("cannot read the identity of " + p)
	}
	root.targets[p] = id
	return id, nil
}

// tmpRootOf returns the root in roots that path is an entry of,
// with the entry's slash-separated path in it, or nil.
// It returns the first root in which path has the shape of an entry.
func tmpRootOf(roots []*tmpRoot, path string) (*tmpRoot, string) {
	for _, root := range roots {
		rel, err := filepath.Rel(root.path, path)
		if err != nil {
			continue
		}
		if rel = filepath.ToSlash(rel); root.fits(rel) {
			return root, rel
		}
	}
	return nil, ""
}

// claudeLoc is Claude Code's directory with symlinks resolved,
// and its identity, or why plonge cannot tell which directory it is.
type claudeLoc struct {
	dir    string
	id     fileID
	reason string
}

// claudeLocation resolves Claude Code's directory, ClaudeTmpDir.
// Its dir is "" when there is none. When ClaudeTmpDir is the path
// that TmpDir names, it is the temporary directory, main.
func (r Runner) claudeLocation(main *tmpRoot) claudeLoc {
	switch {
	case r.ClaudeTmpDir == "":
		return claudeLoc{}
	case filepath.Clean(r.ClaudeTmpDir) == filepath.Clean(r.TmpDir):
		return claudeLoc{dir: main.path, id: main.id}
	case !filepath.IsAbs(r.ClaudeTmpDir):
		return claudeLoc{reason: "it is not an absolute path"}
	}
	dir, err := filepath.EvalSymlinks(r.ClaudeTmpDir)
	if err != nil {
		return claudeLoc{reason: "cannot resolve it: " + err.Error()}
	}
	info, err := os.Stat(dir)
	if err != nil {
		return claudeLoc{reason: "cannot check it: " + err.Error()}
	}
	id, ok := identity(info)
	if !ok {
		return claudeLoc{reason: "cannot read its identity"}
	}
	return claudeLoc{dir: dir, id: id}
}

// claudeMoved returns why Claude Code's directory is no longer
// the one that the rule found when it opened main, or "".
func (r Runner) claudeMoved(main *tmpRoot) string {
	if r.claudeLocation(main) != main.claude {
		return "Claude Code's directory " + r.tilde(r.ClaudeTmpDir) + " changed while plonge checked it"
	}
	return ""
}

// tmpRoots finds Claude Code's directory, as claudeRoot does,
// and returns it after main when the rule reads it.
// The caller must close the second root, when there is one.
func (r Runner) tmpRoots(ctx context.Context, main *tmpRoot) (roots []*tmpRoot, note string) {
	second, note := r.claudeRoot(ctx, main)
	if second != nil {
		return []*tmpRoot{main, second}, note
	}
	return []*tmpRoot{main}, note
}

// claudeRoot opens ClaudeTmpDir, the second directory in which
// the rule reads only the current user's claude-<uid> folder,
// and keeps each root apart from the other.
// It returns nil when there is no second directory, or when it is
// the temporary directory, main; then it adds the second directory's path
// to main's aliases.
// It also returns nil, with a note that says why the rule did not read it,
// when the second directory is not an absolute path, cannot be resolved,
// does not resolve to ClaudeTmpTarget, when that is set,
// or fails the checks of the temporary directory.
// Then it keeps the second directory apart from main, when it knows
// which directory that is; when it does not, or when the second directory
// is main, it sets main.noClaude.
// The caller must close a non-nil result.
func (r Runner) claudeRoot(ctx context.Context, main *tmpRoot) (*tmpRoot, string) {
	loc := r.claudeLocation(main)
	main.claude = loc
	skip := func(reason string) (*tmpRoot, string) {
		return nil, "did not read " + r.tilde(r.ClaudeTmpDir) + ": " + reason
	}
	if loc.reason != "" {
		// Plonge cannot tell whether Claude Code's directory is main
		// or is in an entry of main.
		main.noClaude = "is not read, because plonge cannot check Claude Code's directory " +
			r.tilde(r.ClaudeTmpDir) + ": " + loc.reason
		return skip(loc.reason)
	}
	if loc.dir == "" {
		return nil, ""
	}
	isMain := loc.id == main.id
	if r.ClaudeTmpTarget != "" && loc.dir != r.ClaudeTmpTarget {
		why := "it resolves to " + r.tilde(loc.dir) + ", not " + r.tilde(r.ClaudeTmpTarget)
		if isMain {
			main.noClaude = "is in " + r.tilde(r.ClaudeTmpDir) + ", which " + why
		} else {
			main.reserve(tmpLocation{path: loc.dir, id: loc.id})
		}
		return skip(why)
	}
	if isMain {
		if a := filepath.Clean(r.ClaudeTmpDir); !slices.Contains(main.aliases, a) {
			main.aliases = append(main.aliases, a)
		}
		return nil, ""
	}
	t, mounts, reason := r.openRoot(ctx, loc.dir, "directory")
	if reason == "" && t.id != loc.id {
		t.Close()
		main.noClaude = "is not read, because Claude Code's directory " + r.tilde(r.ClaudeTmpDir) + " changed while plonge checked it"
		return skip("it changed while plonge checked it")
	}
	if reason != "" {
		main.reserve(tmpLocation{path: loc.dir, id: loc.id})
		return skip(reason)
	}
	second := &tmpRoot{tmpDir: t, mounts: mounts, aliases: []string{filepath.Clean(r.ClaudeTmpDir)}, name: "directory " + r.tilde(loc.dir), claudeOnly: true}
	main.reserve(tmpLocation{path: loc.dir, id: loc.id, read: true})
	second.reserve(tmpLocation{path: main.path, id: main.id, read: true})
	return second, ""
}

// claudeCandidates returns the session folders in the claude-<uid> folder
// of root, as claudeSessions does, with a note that says what it read.
// It goes into the folder only by its name on disk, so that its paths
// spell the folder as the file system does.
// It adds claude-<uid> to refused when the rule cannot go into it
// or read it, and then returns no note.
func (r Runner) claudeCandidates(root *tmpRoot, cutoff time.Time, refused *[]tmpRefusal) (sessions []tmpCandidate, recent int, note string) {
	names, err := readNames(root.root)
	if err != nil {
		*refused = append(*refused, tmpRefusal{root.path, "cannot read: " + err.Error()})
		return nil, 0, ""
	}
	name := claudeName()
	if !slices.Contains(names, name) {
		return nil, 0, "found no " + name + " in " + r.tilde(root.path)
	}
	sessions, recent, err = r.claudeSessions(root, name, cutoff, refused)
	if err != nil {
		*refused = append(*refused, tmpRefusal{filepath.Join(root.path, name), err.Error()})
		return nil, 0, ""
	}
	return sessions, recent, "also read " + name + " in " + r.tilde(root.path)
}
