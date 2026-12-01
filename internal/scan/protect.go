package scan

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mattt/plonge/internal/rules"
)

// MarkName is the name of the file that protects a checkout,
// in the Git directory of its work tree, which is where
// git rev-parse --git-path plonge-protect puts it.
// In a linked worktree, that is the worktree's own Git directory,
// so a mark on a main checkout does not cover its linked worktrees.
const MarkName = "plonge-protect"

// NoteMax is the most characters of a note that plonge protect accepts
// and that a report shows.
const NoteMax = 200

// noteRead is how many bytes of a mark plonge reads for its note:
// enough for NoteMax characters of four bytes each.
const noteRead = 4 * NoteMax

// Protection is a checkout whose caches plonge keeps, and why.
// One of Mark, Pattern, and Error is set,
// or Mark and Error when plonge cannot check the mark.
type Protection struct {
	// Project is the first scanned root in which a cache of the checkout
	// was found. It is above the checkout when the checkout is nested in it.
	Project string `json:"project"`
	// Repository is the checkout's top-level folder, as a physical path.
	Repository string `json:"repository"`
	// Spellings are the other paths of Repository through which
	// the user or mise gave a root, which the patterns also match.
	Spellings []string `json:"spellings,omitempty"`
	// Mark is the path of the checkout's mark.
	Mark string `json:"mark,omitempty"`
	// Pattern is the protect pattern that matched the checkout.
	Pattern string `json:"pattern,omitempty"`
	// Note is the first line of the mark, or empty.
	Note string `json:"note"`
	// Error says why plonge could not tell whether the checkout is protected,
	// so it protects it.
	Error string `json:"error,omitempty"`
	// Caches counts the caches that plonge kept; it does not measure them.
	Caches int `json:"caches"`

	// worktree names the physical checkout, by the identity of its folder
	// and Git directory, or is empty; see AddProtected.
	worktree string
}

// AddProtected adds each entry of more to list, and adds the caches
// of an entry for a checkout that list already has to that entry.
// Entries from Protect name the same checkout when its folder and Git
// directory are the same on disk, whatever path reaches them,
// and count each cache once across roots, so their counts add up;
// other entries are the same when their repositories are.
// The first entry keeps its paths.
func AddProtected(list []Protection, more ...Protection) []Protection {
	for _, p := range more {
		i := slices.IndexFunc(list, func(q Protection) bool {
			if q.worktree != "" && p.worktree != "" {
				return q.worktree == p.worktree
			}
			return q.Repository == p.Repository
		})
		if i < 0 {
			list = append(list, p)
		} else {
			list[i].Caches += p.Caches
		}
	}
	return list
}

// checkout is a Git work tree that holds a candidate.
type checkout struct {
	dir  string // the top-level folder, as plonge found it
	top  string // the top-level folder that Git printed, or empty
	mark string // the absolute path of the mark, or empty when err is set
	err  string // why plonge cannot find the mark
	// dirInfo and gitInfo are the top-level folder and the Git directory,
	// so that a checkout replaced at the same path is not the same checkout.
	dirInfo, gitInfo os.FileInfo
	// aliases are the paths of the same physical checkout that the scan
	// found from every root; Protect sets them, and patterns apply to each.
	aliases []string
	// aliasErr says why plonge could not find every alias; with patterns,
	// the checkout might match one, so it counts as protected.
	aliasErr string
}

// key names the physical checkout: the device and inode of its folder
// and Git directory, or, where the system gives no inodes, its paths.
// A checkout with an error has its own key, so it is never joined
// with a sound checkout and its error always counts.
func (ck *checkout) key() string {
	if ck.err != "" {
		return "unknown " + ck.dir
	}
	if ck.dirInfo != nil && ck.gitInfo != nil {
		d, okD := fileKey(ck.dirInfo)
		g, okG := fileKey(ck.gitInfo)
		if okD && okG {
			return fmt.Sprintf("inode %d:%d %d:%d", d.dev, d.ino, g.dev, g.ino)
		}
	}
	return "path " + ck.top
}

// same reports whether a and b are the same checkout, found the same way:
// the same paths, and the same folder and Git directory on disk.
func (a *checkout) same(b *checkout) bool {
	if a.dir != b.dir || a.top != b.top || a.mark != b.mark || a.err != b.err {
		return false
	}
	if (a.dirInfo == nil) != (b.dirInfo == nil) || (a.gitInfo == nil) != (b.gitInfo == nil) {
		return false
	}
	return (a.dirInfo == nil || os.SameFile(a.dirInfo, b.dirInfo)) &&
		(a.gitInfo == nil || os.SameFile(a.gitInfo, b.gitInfo))
}

// gitField runs git rev-parse with args in dir and returns the one field
// that it prints, without the newline that ends it,
// so that a newline in a path cannot split the output.
func gitField(ctx context.Context, dir string, args ...string) (string, error) {
	out, _, err := git(ctx, dir, nil, append([]string{"rev-parse"}, args...)...)
	if err != nil {
		return "", err
	}
	s, ok := strings.CutSuffix(string(out), "\n")
	if !ok {
		return "", fmt.Errorf("unexpected output from git rev-parse %s: %q", strings.Join(args, " "), out)
	}
	return s, nil
}

// discover asks Git for the checkout that holds dir.
// Git runs in dir as given, so the file system follows its symlinks
// and ".." elements in order; plonge does not clean dir first.
// It returns an error when dir is not in a Git work tree,
// and a checkout with err set when Git cannot give the folder or the mark,
// or when plonge cannot read them.
func discover(ctx context.Context, dir string) (*checkout, error) {
	top, err := gitField(ctx, dir, "--show-toplevel")
	if err != nil {
		return nil, err
	}
	ck := &checkout{dir: top, top: top}
	prefix, err := gitField(ctx, dir, "--show-prefix")
	if err != nil || !filepath.IsAbs(top) {
		ck.err = fmt.Sprintf("cannot find the folder of the checkout that holds %s: %v", dir, err)
		return ck, nil
	}
	if found, ok := foundPath(dir); ok {
		ck.dir = foundTop(found, top, prefix)
	}
	// The mark is not one of the files that worktrees share, so it is in
	// the work tree's own Git directory, where --git-path would put it.
	// --git-path with --path-format=absolute resolves a symlink at the mark
	// itself, which would hide a mark that is a symlink, so join the name here.
	gitDir, err := gitField(ctx, dir, "--absolute-git-dir")
	switch {
	case err != nil:
		ck.err = "cannot find the mark: " + err.Error()
		return ck, nil
	case !filepath.IsAbs(gitDir):
		ck.err = fmt.Sprintf("cannot find the mark: git printed %q", gitDir)
		return ck, nil
	}
	ck.mark = filepath.Join(gitDir, MarkName)
	if ck.dirInfo, err = os.Stat(top); err == nil {
		ck.gitInfo, err = os.Stat(gitDir)
	}
	if err != nil {
		ck.err = "cannot read the checkout: " + err.Error()
	}
	return ck, nil
}

// foundPath returns dir as an absolute path that reaches the same folder,
// and false when only the file system can tell where dir leads:
// when it has a ".." element, which may follow a symlink.
func foundPath(dir string) (string, bool) {
	for _, e := range strings.Split(filepath.ToSlash(dir), "/") {
		if e == ".." {
			return "", false
		}
	}
	abs, err := filepath.Abs(dir)
	return abs, err == nil
}

// nestedCheckout asks Git in dir, a folder with a .git entry, for its checkout.
// Git must name dir itself as the top-level folder; when it names another,
// such as an enclosing checkout because the .git entry is not one that Git
// can use, the checkout has an error, which protects it.
func nestedCheckout(ctx context.Context, dir string) *checkout {
	ck, err := discover(ctx, dir)
	if err != nil {
		return &checkout{dir: dir, err: "cannot find the checkout at " + dir + ": " + err.Error()}
	}
	if ck.err != "" {
		return ck
	}
	info, err := os.Stat(dir)
	switch {
	case err != nil:
		ck.err = "cannot read " + dir + ": " + err.Error()
	case !os.SameFile(info, ck.dirInfo):
		ck.err = fmt.Sprintf("Git does not use %s as a checkout; it names %s", filepath.Join(dir, ".git"), ck.top)
	}
	return ck
}

// gitFolders returns dir and the folders above it that have a .git entry,
// outermost first, up to the top of the file system.
func gitFolders(dir string) ([]string, error) {
	var out []string
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		_, err := os.Lstat(filepath.Join(d, ".git"))
		switch {
		case err == nil:
			out = append(out, d)
		case !errors.Is(err, fs.ErrNotExist):
			return nil, fmt.Errorf("cannot check %s for a checkout: %w", d, err)
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	slices.Reverse(out)
	return out, nil
}

// enclosing returns the checkouts at and around the root, outermost first:
// one for each folder with a .git entry at or above the root, and at or above
// the root's checkout rootCk, which Git can place elsewhere, as when the
// HEAD of a checkout at the root is damaged and Git answers with the one
// around it. nestedCheckout gives a checkout with an error, which protects,
// for a .git entry whose checkout Git does not confirm.
func enclosing(ctx context.Context, root string, rootCk *checkout) []*checkout {
	var dirs []string
	for _, base := range []string{root, rootCk.top} {
		if base == "" {
			continue
		}
		found, err := gitFolders(base)
		if err != nil {
			return []*checkout{{dir: base, err: err.Error()}}
		}
		for _, d := range found {
			// The root and Git's top folder can name one folder by two paths,
			// such as a symlink and its target; use the physical path, so the
			// chain holds each checkout once and its order is that of nesting.
			if resolved, err := filepath.EvalSymlinks(d); err == nil {
				d = resolved
			}
			if !slices.Contains(dirs, d) {
				dirs = append(dirs, d)
			}
		}
	}
	slices.SortStableFunc(dirs, func(a, b string) int { return len(a) - len(b) })
	out := make([]*checkout, len(dirs))
	for i, d := range dirs {
		out[i] = nestedCheckout(ctx, d)
	}
	return out
}

// foundTop returns the top-level folder of the checkout that holds dir
// by the path through which plonge reached dir, which can go through a symlink,
// given the folder and the prefix that git rev-parse printed in dir.
func foundTop(dir, top, prefix string) string {
	dir = filepath.Clean(dir)
	prefix = strings.TrimSuffix(prefix, "/")
	if prefix == "" {
		return dir
	}
	if found, ok := strings.CutSuffix(dir, string(filepath.Separator)+filepath.FromSlash(prefix)); ok {
		return found
	}
	return top
}

// verdict is whether a checkout is protected, and why.
type verdict struct {
	mark, pattern, note, err string
}

func (v verdict) protected() bool {
	return v.mark != "" || v.pattern != "" || v.err != ""
}

func (v verdict) reason() string {
	switch {
	case v.err != "":
		return "protected: " + v.err
	case v.mark != "":
		return "protected: mark at " + v.mark
	default:
		return "protected: protect lists " + v.pattern
	}
}

// check reports whether ck is protected now: by its mark,
// or by the patterns, as patternVerdict describes.
// A mark always protects, whatever the patterns say.
// It fails closed: only a mark that lstat reports does not exist
// leaves the checkout to the patterns.
func (ck *checkout) check(patterns []string) verdict {
	if ck.err != "" {
		return verdict{err: ck.err}
	}
	info, err := os.Lstat(ck.mark)
	switch {
	case err == nil:
		v := verdict{mark: ck.mark}
		if info.Mode().IsRegular() {
			v.note = readNote(ck.mark)
		}
		return v
	case !errors.Is(err, fs.ErrNotExist):
		return verdict{mark: ck.mark, err: "cannot check the mark at " + ck.mark + ": " + err.Error()}
	}
	return ck.patternVerdict(patterns)
}

// patternVerdict applies patterns to the checkout's top-level folder
// as plonge found it, as Git printed it, and with symlinks resolved,
// and to each alias, the paths through which other roots found it,
// as rules.ProtectedBy does, and protects the checkout when they protect
// any of these forms. A folder that cannot be resolved for a reason other than
// that it does not exist protects the checkout.
func (ck *checkout) patternVerdict(patterns []string) verdict {
	if len(patterns) == 0 {
		return verdict{}
	}
	forms, err := ck.forms()
	if err != nil {
		return verdict{err: err.Error()}
	}
	for _, f := range forms {
		if p, ok := rules.ProtectedBy(patterns, f); ok {
			return verdict{pattern: p}
		}
	}
	// A path that plonge could not find might match.
	if ck.aliasErr != "" {
		return verdict{err: ck.aliasErr}
	}
	return verdict{}
}

// forms returns the paths of the checkout that the patterns match,
// clean, slash-separated, and without repeats: its folder, its aliases,
// the folder that Git printed, and its folder with symlinks resolved.
func (ck *checkout) forms() ([]string, error) {
	var forms []string
	add := func(p string) {
		if p = filepath.ToSlash(filepath.Clean(p)); !slices.Contains(forms, p) {
			forms = append(forms, p)
		}
	}
	add(ck.dir)
	for _, a := range ck.aliases {
		add(a)
	}
	if ck.top != "" {
		add(ck.top)
	}
	resolved, err := filepath.EvalSymlinks(ck.dir)
	switch {
	case err == nil:
		add(resolved)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, errors.New("cannot resolve " + ck.dir + ": " + err.Error())
	}
	return forms, nil
}

// readNote returns the first line of the mark at path, as CleanNote
// shows it, or "". It does not follow a symlink, does not wait on a FIFO,
// and reads only a regular file. The note is for people;
// plonge does not parse the mark.
func readNote(path string) string {
	f, err := openNote(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	buf := make([]byte, noteRead)
	n, _ := f.Read(buf)
	line, _, _ := strings.Cut(string(buf[:n]), "\n")
	return CleanNote(line)
}

// CleanNote returns note as a report shows it: without control characters
// or the bytes of an incomplete character, with surrounding space removed,
// and cut after NoteMax characters.
func CleanNote(note string) string {
	note = strings.ToValidUTF8(note, "")
	note = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, note)
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > NoteMax {
		note = string([]rune(note)[:NoteMax])
	}
	return note
}

// chains finds the checkouts of one root.
type chains struct {
	ctx   context.Context
	root  string
	above []*checkout // the checkouts that hold the root's checkout
	byDir map[string]*checkout
}

func newChains(ctx context.Context, root string, rootCk *checkout) *chains {
	return &chains{ctx: ctx, root: root, above: enclosing(ctx, root, rootCk), byDir: map[string]*checkout{root: rootCk}}
}

// chain returns the checkouts that hold path, outermost first:
// the checkouts that hold the root's checkout, the root's checkout,
// then each nested repository between the root and path.
func (g *chains) chain(path string, repos []string) []*checkout {
	var nested []string
	for _, repo := range repos {
		if Inside(path, repo) {
			nested = append(nested, repo)
		}
	}
	slices.SortFunc(nested, func(a, b string) int { return len(a) - len(b) })
	out := append(slices.Clone(g.above), g.byDir[g.root])
	for _, dir := range nested {
		ck, ok := g.byDir[dir]
		if !ok {
			ck = nestedCheckout(g.ctx, dir)
			g.byDir[dir] = ck
		}
		out = append(out, ck)
	}
	return out
}

// Protect leaves out of every root the candidates in a protected checkout,
// and counts them in the root's Protected list.
// It decides for each physical checkout and each physical cache,
// not for each path. It joins the checkouts that all roots found
// by the identity of their folders and Git directories, gives each one
// every spelling that it knows, and applies the marks and patterns once.
// It then joins the candidates that are the same folder on disk, which
// two roots can reach by paths that differ, as in case on a file system
// that ignores case, and keeps all of them when any of their chains
// of checkouts is protected. Verify checks all those chains again.
// A candidate counts under the outermost protected checkout that holds it,
// and each cache counts once, in the first root that reaches it.
func Protect(roots []Root, patterns []string, spellings []Spelling) {
	type group struct {
		cks []*checkout
		v   verdict
	}
	type ref struct{ i, j int }
	groups := map[string]*group{}
	var order []*group
	byCache := map[string][]ref{}
	var caches []string
	for i := range roots {
		for j := range roots[i].Candidates {
			c := &roots[i].Candidates[j]
			c.patterns, c.spellings = patterns, spellings
			for _, ck := range c.guards {
				g, ok := groups[ck.key()]
				if !ok {
					g = &group{}
					groups[ck.key()] = g
					order = append(order, g)
				}
				if !slices.Contains(g.cks, ck) {
					g.cks = append(g.cks, ck)
				}
			}
			k := pathKey(c.Path)
			if _, ok := byCache[k]; !ok {
				caches = append(caches, k)
			}
			byCache[k] = append(byCache[k], ref{i, j})
		}
	}
	for _, g := range order {
		var paths []string
		var aliasErr string
		for _, ck := range g.cks {
			for _, p := range []string{ck.dir, ck.top} {
				if p != "" && !slices.Contains(paths, p) {
					paths = append(paths, p)
				}
			}
		}
		for _, p := range slices.Clone(paths) {
			more, err := spellingsOf(p, spellings)
			if err != nil && aliasErr == "" {
				aliasErr = "cannot find every path of " + p + ": " + err.Error()
			}
			for _, s := range more {
				if !slices.Contains(paths, s) {
					paths = append(paths, s)
				}
			}
		}
		for _, ck := range g.cks {
			ck.aliases, ck.aliasErr = paths, aliasErr
		}
		g.v = g.cks[0].check(patterns)
	}
	protectedBy := func(c *Candidate) *checkout {
		for _, ck := range c.guards {
			if groups[ck.key()].v.protected() {
				return ck
			}
		}
		return nil
	}
	by := map[ref]*checkout{}
	for _, k := range caches {
		refs := byCache[k]
		var chainsSeen []observedChain
		var ck *checkout
		for _, r := range refs {
			c := &roots[r.i].Candidates[r.j]
			chainsSeen = append(chainsSeen, observedChain{root: roots[r.i].Path, path: c.Path, guards: c.guards})
			if ck == nil {
				ck = protectedBy(c)
			}
		}
		for _, r := range refs {
			c := &roots[r.i].Candidates[r.j]
			c.chains = chainsSeen
			if own := protectedBy(c); own != nil {
				by[r] = own
			} else if ck != nil {
				by[r] = ck
			}
		}
	}
	counted := map[string]bool{}
	for i := range roots {
		r := &roots[i]
		index := map[*group]int{}
		var kept []Candidate
		for j, c := range r.Candidates {
			ck := by[ref{i, j}]
			if ck == nil {
				kept = append(kept, c)
				continue
			}
			g := groups[ck.key()]
			n, ok := index[g]
			if !ok {
				n = len(r.Protected)
				index[g] = n
				more, _ := spellingsOf(ck.dir, spellings)
				r.Protected = append(r.Protected, Protection{
					Project: r.Path, Repository: ck.dir, Spellings: more,
					Mark: g.v.mark, Pattern: g.v.pattern, Note: g.v.note, Error: g.v.err,
					worktree: ck.key(),
				})
			}
			if id := pathKey(c.Path); !counted[id] {
				counted[id] = true
				r.Protected[n].Caches++
			}
		}
		r.Candidates = kept
	}
}

// Paths returns the physical path of the cache and its path through each
// root that the user or mise gave, for checks that match paths as written,
// such as the command lines of processes. It fails when plonge cannot find
// every such path.
func (c Candidate) Paths() ([]string, error) {
	more, err := spellingsOf(c.Path, c.spellings)
	return append([]string{c.Path}, more...), err
}

// pathKey names the file at path by its device and inode,
// or by its path where plonge cannot read them.
func pathKey(path string) string {
	if info, err := os.Lstat(path); err == nil {
		if k, ok := fileKey(info); ok {
			return fmt.Sprintf("inode %d:%d", k.dev, k.ino)
		}
	}
	return "path " + path
}

// WithPatterns returns c with the protect patterns that Verify applies,
// such as the patterns of rules read again just before deletion.
func (c Candidate) WithPatterns(patterns []string) Candidate {
	c.patterns = patterns
	return c
}

// protectRefusal finds the checkouts that hold c again, as at the scan,
// and the managed SwiftPM checkouts inside c, from the list in managed
// that the last guard walk gave.
// It returns why c must not be deleted: one of them is protected,
// plonge cannot find them, or they are not the checkouts of the scan.
// The patterns apply to each enclosing checkout through every path
// through which the scan found it, from any root.
// It returns "" when c may be deleted.
func protectRefusal(ctx context.Context, root string, c Candidate, managed []string) string {
	seen := c.chains
	if len(seen) == 0 {
		seen = []observedChain{{root: root, path: c.Path, guards: c.guards}}
	}
	// Each root that reached this cache, through its own path, found its own
	// checkouts around it; find each chain again and check it now.
	for _, oc := range seen {
		chain, why := buildChain(ctx, oc.root, oc.path)
		if why != "" {
			return why
		}
		if !slices.EqualFunc(chain, oc.guards, (*checkout).same) {
			return "its checkouts changed after the scan"
		}
		for i, ck := range chain {
			ck.aliases, ck.aliasErr = oc.guards[i].aliases, oc.guards[i].aliasErr
			if v := ck.check(c.patterns); v.protected() {
				return v.reason()
			}
		}
	}
	current := make([]*checkout, len(managed))
	for i, tree := range managed {
		current[i] = aliased(nestedCheckout(ctx, tree), c.spellings)
	}
	if c.managed != nil && !c.managed.matches(current) {
		return "its SwiftPM checkouts changed after the scan"
	}
	for _, ck := range current {
		if v := ck.check(c.patterns); v.protected() {
			return repoReason(c.Path, ck.dir, "a Git repository") + " that is " + v.reason()
		}
	}
	return ""
}

// aliased gives ck the spellings of its folder, so the patterns match them,
// or the error that kept plonge from finding them all.
func aliased(ck *checkout, spellings []Spelling) *checkout {
	for _, p := range []string{ck.dir, ck.top} {
		if p == "" {
			continue
		}
		more, err := spellingsOf(p, spellings)
		if err != nil && ck.aliasErr == "" {
			ck.aliasErr = "cannot find every path of " + p + ": " + err.Error()
		}
		for _, s := range more {
			if !slices.Contains(ck.aliases, s) {
				ck.aliases = append(ck.aliases, s)
			}
		}
	}
	return ck
}

// observedChain is the chain of checkouts that a scan from root found
// around the cache at path.
type observedChain struct {
	root, path string
	guards     []*checkout
}

// buildChain finds the checkouts around the cache at path, as Detect does
// from root: the checkouts at and around the root, the root's checkout,
// and each nested checkout between the root and path, outermost first.
// It returns why the cache must be kept when it cannot find them.
func buildChain(ctx context.Context, root, path string) ([]*checkout, string) {
	rootCk, err := discover(ctx, root)
	if err != nil {
		return nil, "protected: cannot find the checkout that holds " + root + ": " + err.Error()
	}
	nested, err := nestedDirs(root, path)
	if err != nil {
		return nil, "protected: " + err.Error()
	}
	chain := append(enclosing(ctx, root, rootCk), rootCk)
	for _, dir := range nested {
		chain = append(chain, nestedCheckout(ctx, dir))
	}
	return chain, ""
}

// managedSnapshot records the SwiftPM checkouts that Measure let through
// in a cache, so that Verify can tell when they change.
// Candidates share it through a pointer, because Measure works on copies.
type managedSnapshot struct {
	recorded bool
	cks      []*checkout
}

// record keeps the checkouts of the work trees in trees.
func (m *managedSnapshot) record(ctx context.Context, trees []string) {
	m.cks = make([]*checkout, len(trees))
	for i, tree := range trees {
		m.cks[i] = nestedCheckout(ctx, tree)
	}
	m.recorded = true
}

// matches reports whether current are the recorded checkouts:
// the same paths, none added or removed, each the same on disk.
// Without a record, only no checkouts match.
func (m *managedSnapshot) matches(current []*checkout) bool {
	if !m.recorded {
		return len(current) == 0
	}
	if len(current) != len(m.cks) {
		return false
	}
	for _, ck := range current {
		i := slices.IndexFunc(m.cks, func(o *checkout) bool { return o.dir == ck.dir })
		if i < 0 || !m.cks[i].same(ck) {
			return false
		}
	}
	return true
}

// nestedDirs returns the folders strictly between root and path
// that have a .git entry, outermost first.
// It stops at root, at the top of the file system, and at the first folder
// that is not below root, so it always ends.
func nestedDirs(root, path string) ([]string, error) {
	root = filepath.Clean(root)
	var nested []string
	for dir := filepath.Dir(path); dir != root && Inside(dir, root); {
		_, err := os.Lstat(filepath.Join(dir, ".git"))
		switch {
		case err == nil:
			nested = append(nested, dir)
		case !errors.Is(err, fs.ErrNotExist):
			return nil, fmt.Errorf("cannot check %s for a checkout: %w", dir, err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	slices.Reverse(nested)
	return nested, nil
}

// FindMark returns the top-level folder of the Git work tree that holds dir
// and the absolute path of its mark, which need not exist.
// Git runs in dir as given, as discover describes, so a ".." after a symlink
// leads where the file system leads. The folder is the path through which
// dir reaches it when plonge can tell, and otherwise the path that Git prints.
func FindMark(ctx context.Context, dir string) (top, mark string, err error) {
	ck, err := discover(ctx, dir)
	if err != nil {
		return "", "", fmt.Errorf("%s is not in a Git work tree: %w", dir, err)
	}
	if ck.err != "" {
		return "", "", errors.New(ck.err)
	}
	return ck.dir, ck.mark, nil
}

// PatternProtection applies patterns to the checkout that holds dir,
// on the paths of the checkout that it checked: dir's path to it,
// the path that Git prints, and the physical path.
// It returns the pattern that decides, which is the one that protects
// a path when one does, or else the last negation that matched, or "",
// whether the checkout is protected, and the checked paths.
// A scan that reaches the checkout through another path can still match
// a pattern for that path. It does not look at the mark.
// It fails when plonge cannot tell.
func PatternProtection(ctx context.Context, dir string, patterns []string) (pattern string, protected bool, checked []string, err error) {
	ck, err := discover(ctx, dir)
	if err != nil {
		return "", false, nil, err
	}
	if ck.err != "" {
		return "", false, nil, errors.New(ck.err)
	}
	// Map the path as given onto the checkout, as a scan maps a root:
	// each folder of it that is the checkout on disk is another path of it,
	// such as /alias/app for /alias/app/manual when manual leads to docs.
	if found, ok := foundPath(dir); ok {
		_, spellings, _ := ResolveRoots([]string{found})
		aliased(ck, spellings)
		if ck.aliasErr != "" && len(patterns) > 0 {
			return "", false, nil, errors.New(ck.aliasErr)
		}
	}
	if checked, err = ck.forms(); err != nil {
		return "", false, nil, err
	}
	for _, f := range checked {
		p, ok := rules.ProtectedBy(patterns, f)
		if ok {
			return p, true, checked, nil
		}
		if p != "" {
			pattern = p
		}
	}
	return pattern, false, checked, nil
}
