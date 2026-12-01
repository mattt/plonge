package scan

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mattt/plonge/internal/procs"
	"github.com/mattt/plonge/internal/rules"
)

// serviceRepo makes a repository with an ignored .venv and node_modules.
func serviceRepo(t *testing.T, root string) {
	t.Helper()
	newRepo(t, root, map[string]string{".gitignore": ".venv/\nnode_modules/\n"})
	caches(t, root)
}

func caches(t *testing.T, root string) {
	t.Helper()
	write(t, filepath.Join(root, ".venv", "bin", "python"), "")
	write(t, filepath.Join(root, "node_modules", "dep", "index.js"), "")
}

func mark(t *testing.T, dir, note string) string {
	t.Helper()
	_, m, err := FindMark(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m, []byte(note), 0o644); err != nil {
		t.Fatal(err)
	}
	return m
}

func detect(t *testing.T, root string, patterns ...string) Root {
	t.Helper()
	r := rules.Default()
	r.Protect = patterns
	roots := []Root{Detect(context.Background(), root, r)}
	Protect(roots, patterns, nil)
	return roots[0]
}

// physicalTempDir returns a temporary folder by its physical path,
// as the engine gives roots to the scan after ResolveRoots;
// the macOS temporary folder is behind a symlink, and Linux's is not.
func physicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDetectKeepsMarkedCheckout(t *testing.T) {
	isolateGit(t)
	root := filepath.Join(physicalTempDir(t), "bot")
	serviceRepo(t, root)
	if got := detect(t, root); len(got.Candidates) != 2 || len(got.Protected) != 0 {
		t.Fatalf("unmarked: candidates %+v, protected %+v", got.Candidates, got.Protected)
	}

	m := mark(t, root, "bot.service\nignored second line\n")
	if want := filepath.Join(".git", MarkName); !strings.HasSuffix(m, want) {
		t.Errorf("mark %s, want it to end with %s", m, want)
	}
	got := detect(t, root)
	want := []Protection{{Project: root, Repository: root, Mark: m, Note: "bot.service", Caches: 2}}
	if len(got.Candidates) != 0 || len(got.Refused) != 0 || !reflect.DeepEqual(visible(got.Protected), want) {
		t.Errorf("candidates %+v, refused %+v, protected %+v", got.Candidates, got.Refused, got.Protected)
	}

	// git clean removes the caches but not the mark, which is in .git.
	run(t, root, "clean", "-q", "-fdx")
	if _, err := os.Lstat(m); err != nil {
		t.Fatalf("git clean removed the mark: %v", err)
	}
	caches(t, root)
	if got := detect(t, root); len(got.Candidates) != 0 || len(got.Protected) != 1 {
		t.Errorf("after git clean: candidates %+v, protected %+v", got.Candidates, got.Protected)
	}
}

// TestDetectMarkFailsClosed protects a checkout whose mark is not a file.
func TestDetectMarkFailsClosed(t *testing.T) {
	isolateGit(t)
	for name, makeMark := range map[string]func(t *testing.T, m string){
		"directory": func(t *testing.T, m string) {
			if err := os.Mkdir(m, 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"dangling symlink": func(t *testing.T, m string) {
			if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), m); err != nil {
				t.Fatal(err)
			}
		},
		"symlink to a file with a note": func(t *testing.T, m string) {
			target := filepath.Join(t.TempDir(), "note")
			write(t, target, "secret\n")
			if err := os.Symlink(target, m); err != nil {
				t.Fatal(err)
			}
		},
		// readNote must not wait for a writer.
		"named pipe": func(t *testing.T, m string) { mkfifo(t, m) },
	} {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "app")
			serviceRepo(t, root)
			_, m, err := FindMark(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			makeMark(t, m)
			got := detect(t, root)
			if len(got.Candidates) != 0 || len(got.Protected) != 1 || got.Protected[0].Mark != m || got.Protected[0].Note != "" {
				t.Errorf("candidates %+v, protected %+v", got.Candidates, got.Protected)
			}
		})
	}
}

// TestDetectMarkInLinkedWorktree gives a linked worktree its own mark,
// separate from the main checkout's.
func TestDetectMarkInLinkedWorktree(t *testing.T) {
	isolateGit(t)
	dir := physicalTempDir(t)
	main, wt := filepath.Join(dir, "main"), filepath.Join(dir, "wt")
	serviceRepo(t, main)
	run(t, main, "worktree", "add", "-q", "--detach", wt)
	caches(t, wt)

	// With no mark there, the joined path is the one that Git gives.
	for _, dir := range []string{main, wt} {
		_, m, err := FindMark(context.Background(), dir)
		if want := gitOut(t, dir, "rev-parse", "--path-format=absolute", "--git-path", MarkName); err != nil || m != want {
			t.Errorf("FindMark(%s) = %q, %v; want %q", dir, m, err, want)
		}
	}
	mainMark := mark(t, main, "")
	if got := detect(t, wt); len(got.Candidates) != 2 || len(got.Protected) != 0 {
		t.Errorf("main marked: worktree candidates %+v, protected %+v", got.Candidates, got.Protected)
	}
	remove(t, mainMark)

	wtMark := mark(t, wt, "")
	if !strings.Contains(filepath.ToSlash(wtMark), "/.git/worktrees/wt/"+MarkName) {
		t.Errorf("worktree mark %s", wtMark)
	}
	if got := detect(t, wt); len(got.Candidates) != 0 || len(got.Protected) != 1 || got.Protected[0].Repository != wt {
		t.Errorf("worktree marked: candidates %+v, protected %+v", got.Candidates, got.Protected)
	}
	if got := detect(t, main); len(got.Candidates) != 2 || len(got.Protected) != 0 {
		t.Errorf("worktree marked: main candidates %+v, protected %+v", got.Candidates, got.Protected)
	}
}

// TestDetectMarkInNestedCheckout protects the caches of a nested checkout
// and leaves those of the outer one.
func TestDetectMarkInNestedCheckout(t *testing.T) {
	isolateGit(t)
	root := filepath.Join(t.TempDir(), "outer")
	serviceRepo(t, root)
	inner := filepath.Join(root, "services", "bot")
	serviceRepo(t, inner)

	m := mark(t, inner, "")
	got := detect(t, root)
	want := []Protection{{Project: root, Repository: inner, Mark: m, Caches: 2}}
	if !reflect.DeepEqual(visible(got.Protected), want) {
		t.Errorf("protected %+v, want %+v", got.Protected, want)
	}
	if found := found(got); len(found) != 2 || found[".venv"] == "" || found["node_modules"] == "" {
		t.Errorf("candidates %v, want the outer caches", found)
	}

	// A mark on the outer checkout covers the nested one too.
	outer := mark(t, root, "")
	got = detect(t, root)
	if len(got.Candidates) != 0 || len(got.Protected) != 1 || got.Protected[0].Mark != outer || got.Protected[0].Caches != 4 {
		t.Errorf("outer marked: candidates %+v, protected %+v", got.Candidates, got.Protected)
	}
}

// TestVerifyRefusesMarkAddedAfterScan stops a deletion when a checkout
// is marked after the scan, in the root's checkout or a nested one.
func TestVerifyRefusesMarkAddedAfterScan(t *testing.T) {
	isolateGit(t)
	root := filepath.Join(t.TempDir(), "outer")
	serviceRepo(t, root)
	inner := filepath.Join(root, "services", "bot")
	serviceRepo(t, inner)

	roots := []Root{detect(t, root)}
	Measure(context.Background(), roots)
	if len(roots[0].Candidates) != 4 {
		t.Fatalf("candidates %+v", roots[0].Candidates)
	}
	byPath := map[string]Candidate{}
	for _, c := range roots[0].Candidates {
		byPath[c.Path] = c
	}
	innerCache, outerCache := byPath[filepath.Join(inner, ".venv")], byPath[filepath.Join(root, ".venv")]
	if reason, err := Verify(context.Background(), root, innerCache); err != nil || reason != "" {
		t.Fatalf("before mark: reason %q, err %v", reason, err)
	}

	m := mark(t, inner, "")
	if reason, err := Verify(context.Background(), root, innerCache); err != nil || reason != "protected: mark at "+m {
		t.Errorf("inner marked: reason %q, err %v", reason, err)
	}
	if reason, err := Verify(context.Background(), root, outerCache); err != nil || reason != "" {
		t.Errorf("inner marked, outer cache: reason %q, err %v", reason, err)
	}
	m = mark(t, root, "")
	if reason, err := Verify(context.Background(), root, outerCache); err != nil || reason != "protected: mark at "+m {
		t.Errorf("outer marked: reason %q, err %v", reason, err)
	}
}

func TestDetectProtectPatterns(t *testing.T) {
	isolateGit(t)
	srv := filepath.Join(physicalTempDir(t), "srv")
	app, app2, deep := filepath.Join(srv, "app"), filepath.Join(srv, "app2"), filepath.Join(srv, "team", "api")
	for _, root := range []string{app, app2, deep} {
		serviceRepo(t, root)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(srv, alias); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(srv)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		pattern string
		want    []string // the roots that the pattern protects
	}{
		{srv + "/*", []string{app, app2}},
		{srv + "/**", []string{app, app2, deep}},
		{srv + "/app", []string{app}},
		{"app", []string{app}},
		{"api", []string{deep}},
		{srv + "/**/api", []string{deep}},
		{resolved + "/app2", []string{app2}},
		{filepath.Join(srv, "other"), nil},
	}
	for _, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			pattern, err := rules.ProtectPattern(tt.pattern)
			if err != nil {
				t.Fatal(err)
			}
			for _, root := range []string{app, app2, deep} {
				got := detect(t, root, pattern)
				want := []Protection{}
				if slices.Contains(tt.want, root) {
					want = append(want, Protection{Project: root, Repository: root, Pattern: pattern, Caches: 2})
				}
				if !reflect.DeepEqual(visible(got.Protected), want) || len(got.Candidates)+2*len(want) != 2 {
					t.Errorf("%s: candidates %+v, protected %+v, want %+v", root, got.Candidates, got.Protected, want)
				}
			}
		})
	}

	// A root given through a symlink is scanned at its physical path,
	// and a pattern matches the checkout both through the given path and
	// at the physical path. The report names the physical checkout,
	// with the given path among its spellings.
	viaAlias := filepath.Join(alias, "app")
	realApp := filepath.Join(resolved, "app")
	scan := func(root, pattern string) Root {
		t.Helper()
		physical, spellings, failed := ResolveRoots([]string{root})
		if len(physical) != 1 || len(failed) != 0 {
			t.Fatalf("ResolveRoots(%s) = %q, %+v", root, physical, failed)
		}
		r := rules.Default()
		r.Protect = []string{pattern}
		return Run(context.Background(), physical, r, spellings)[0]
	}
	for _, pattern := range []string{alias + "/app", resolved + "/app"} {
		got := scan(viaAlias, pattern)
		if len(got.Candidates) != 0 || len(got.Protected) != 1 {
			t.Fatalf("%s through %s: candidates %+v, protected %+v", pattern, viaAlias, got.Candidates, got.Protected)
		}
		p := got.Protected[0]
		if p.Project != realApp || p.Repository != realApp || p.Pattern != pattern || p.Caches != 2 || !slices.Contains(p.Spellings, viaAlias) {
			t.Errorf("%s through %s: protected %+v, want %s, with %s among its spellings", pattern, viaAlias, p, realApp, viaAlias)
		}
	}
	// A root inside a checkout matches by the checkout's top-level folder.
	sub := filepath.Join(viaAlias, "sub")
	write(t, filepath.Join(sub, "node_modules", "x.js"), "")
	got := scan(sub, viaAlias)
	if len(got.Candidates) != 0 || len(got.Protected) != 1 {
		t.Fatalf("root in a checkout: candidates %+v, protected %+v", got.Candidates, got.Protected)
	}
	if p := got.Protected[0]; p.Project != filepath.Join(realApp, "sub") || p.Repository != realApp || p.Pattern != viaAlias || !slices.Contains(p.Spellings, viaAlias) {
		t.Errorf("root in a checkout: protected %+v", p)
	}
}

// TestDetectRootThroughSymlinkIntoSubfolder finds the mark of a checkout
// whose root plonge reaches through a symlink to a folder inside it,
// where a relative Git path joined to the root would miss the mark.
func TestDetectRootThroughSymlinkIntoSubfolder(t *testing.T) {
	isolateGit(t)
	repo := filepath.Join(t.TempDir(), "app")
	serviceRepo(t, repo)
	write(t, filepath.Join(repo, "web", "site", "node_modules", "x.js"), "")
	link := filepath.Join(t.TempDir(), "web")
	if err := os.Symlink(filepath.Join(repo, "web"), link); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(link, "site")
	if got := detect(t, root); len(got.Candidates) != 1 || len(got.Protected) != 0 {
		t.Fatalf("unmarked: candidates %+v, protected %+v", got.Candidates, got.Protected)
	}
	m := mark(t, repo, "")
	if _, got, err := FindMark(context.Background(), root); err != nil || got != m {
		t.Errorf("FindMark(%s) = %q, %v; want %q", root, got, err, m)
	}
	got := detect(t, root)
	if len(got.Candidates) != 0 || len(got.Protected) != 1 || got.Protected[0].Mark != m {
		t.Errorf("candidates %+v, protected %+v, want mark %s", got.Candidates, got.Protected, m)
	}
}

func TestDetectProtectNegation(t *testing.T) {
	isolateGit(t)
	srv := filepath.Join(t.TempDir(), "srv")
	app, app2 := filepath.Join(srv, "app"), filepath.Join(srv, "app2")
	serviceRepo(t, app)
	serviceRepo(t, app2)
	patterns := []string{srv + "/**", "!" + app}
	if got := detect(t, app, patterns...); len(got.Protected) != 0 || len(got.Candidates) != 2 {
		t.Errorf("negated app: candidates %+v, protected %+v", got.Candidates, got.Protected)
	}
	if got := detect(t, app2, patterns...); len(got.Protected) != 1 || got.Protected[0].Pattern != srv+"/**" {
		t.Errorf("app2: candidates %+v, protected %+v", got.Candidates, got.Protected)
	}
	// A mark protects whatever the patterns say.
	m := mark(t, app, "")
	if got := detect(t, app, patterns...); len(got.Protected) != 1 || got.Protected[0].Mark != m {
		t.Errorf("marked app: candidates %+v, protected %+v", got.Candidates, got.Protected)
	}
}

// TestVerifyReadsCheckoutsAgain refuses a deletion when the patterns
// read before it protect the checkout, or when the checkouts differ
// from those of the scan.
func TestVerifyReadsCheckoutsAgain(t *testing.T) {
	isolateGit(t)
	root := filepath.Join(t.TempDir(), "app")
	serviceRepo(t, root)
	roots := []Root{detect(t, root)}
	Measure(context.Background(), roots)
	c := roots[0].Candidates[0]
	if reason, err := Verify(context.Background(), root, c); err != nil || reason != "" {
		t.Fatalf("before: reason %q, err %v", reason, err)
	}
	reason, err := Verify(context.Background(), root, c.WithPatterns([]string{root}))
	if err != nil || reason != "protected: protect lists "+root {
		t.Errorf("new pattern: reason %q, err %v", reason, err)
	}
	reason, err = Verify(context.Background(), root, c.WithPatterns([]string{root, "!" + root}))
	if err != nil || reason != "" {
		t.Errorf("negated pattern: reason %q, err %v", reason, err)
	}
	changed := *c.guards[0]
	changed.mark += "-elsewhere"
	c.guards, c.chains = []*checkout{&changed}, nil
	if reason, err := Verify(context.Background(), root, c); err != nil || reason != "its checkouts changed after the scan" {
		t.Errorf("changed checkout: reason %q, err %v", reason, err)
	}
}

// TestMeasureRefusesProtectedSwiftPMCheckout refuses a SwiftPM cache
// that holds a managed checkout that is protected,
// at the scan and right before deletion.
func TestMeasureRefusesProtectedSwiftPMCheckout(t *testing.T) {
	isolateGit(t)
	p := newSwiftPackage(t, ".build", "")
	if c, reason := measureOne(t, p.root); c == nil {
		t.Fatalf("unprotected: refused: %s", reason)
	}
	roots := []Root{detect(t, p.root)}
	Measure(context.Background(), roots)
	if len(roots[0].Candidates) != 1 {
		t.Fatalf("candidates %+v, refused %+v", roots[0].Candidates, roots[0].Refused)
	}
	c := roots[0].Candidates[0]

	m := mark(t, p.checkout, "")
	want := "contains a Git repository at checkouts/dep that is protected: mark at " + m
	if _, reason := measureOne(t, p.root); reason != want {
		t.Errorf("marked: reason %q, want %q", reason, want)
	}
	if reason, err := Verify(context.Background(), p.root, c); err != nil || reason != want {
		t.Errorf("marked after the scan: reason %q, err %v", reason, err)
	}
	remove(t, m)

	got := detect(t, p.root, "dep")
	roots = []Root{got}
	Measure(context.Background(), roots)
	if len(roots[0].Refused) != 1 || !strings.HasSuffix(roots[0].Refused[0].Reason, "that is protected: protect lists dep") {
		t.Errorf("pattern: candidates %+v, refused %+v", roots[0].Candidates, roots[0].Refused)
	}
}

func TestCleanNote(t *testing.T) {
	long := strings.Repeat("é", NoteMax+5)
	for in, want := range map[string]string{
		"  bot.service ":             "bot.service",
		"a\x1b[31mb\tc":              "a[31mbc",
		"ok\xff":                     "ok",
		long:                         strings.Repeat("é", NoteMax),
		strings.Repeat("x", NoteMax): strings.Repeat("x", NoteMax),
	} {
		if got := CleanNote(in); got != want {
			t.Errorf("CleanNote(%q) = %q, want %q", in, got, want)
		}
	}
}

// visible returns ps without the work tree keys, which tests cannot predict,
// and as an empty slice when there are none.
func visible(ps []Protection) []Protection {
	out := []Protection{}
	for _, p := range ps {
		p.worktree = ""
		out = append(out, p)
	}
	return out
}

// TestVerifyChecksProtectionLast reads the patterns and checks the managed
// checkouts after the slower checks: the patterns callback runs last,
// and a SwiftPM dependency that it marks still stops the deletion.
func TestVerifyChecksProtectionLast(t *testing.T) {
	isolateGit(t)
	p := newSwiftPackage(t, ".build", "")
	roots := []Root{detect(t, p.root)}
	Measure(context.Background(), roots)
	if len(roots[0].Candidates) != 1 {
		t.Fatalf("candidates %+v, refused %+v", roots[0].Candidates, roots[0].Refused)
	}
	c := roots[0].Candidates[0]

	var m string
	markLate := func() ([]string, error) {
		m = mark(t, p.checkout, "")
		return nil, nil
	}
	reason, err := VerifyWith(context.Background(), p.root, c, markLate)
	if want := "contains a Git repository at checkouts/dep that is protected: mark at " + m; err != nil || reason != want {
		t.Errorf("dependency marked during the checks: reason %q, err %v; want %q", reason, err, want)
	}
	remove(t, m)

	reason, err = VerifyWith(context.Background(), p.root, c, func() ([]string, error) { return []string{p.root}, nil })
	if err != nil || reason != "protected: protect lists "+p.root {
		t.Errorf("pattern added during the checks: reason %q, err %v", reason, err)
	}
	reason, err = VerifyWith(context.Background(), p.root, c, func() ([]string, error) { return nil, errors.New("bad rules") })
	if err != nil || reason != "protected: cannot read the protect patterns: bad rules" {
		t.Errorf("unreadable patterns: reason %q, err %v", reason, err)
	}
}

// TestVerifyRefusesReplacedCheckout refuses a deletion when another
// repository has taken the place of the scanned one at the same path.
func TestVerifyRefusesReplacedCheckout(t *testing.T) {
	isolateGit(t)
	root := filepath.Join(t.TempDir(), "app")
	serviceRepo(t, root)
	roots := []Root{detect(t, root)}
	Measure(context.Background(), roots)
	c := roots[0].Candidates[0]
	if reason, err := Verify(context.Background(), root, c); err != nil || reason != "" {
		t.Fatalf("before: reason %q, err %v", reason, err)
	}
	// Keep the old Git directory, so the new one cannot reuse its inode.
	if err := os.Rename(filepath.Join(root, ".git"), filepath.Join(t.TempDir(), "old.git")); err != nil {
		t.Fatal(err)
	}
	run(t, root, "init", "-q")
	if reason, err := Verify(context.Background(), root, c); err != nil || reason != "its checkouts changed after the scan" {
		t.Errorf("replaced: reason %q, err %v", reason, err)
	}
}

// TestFindMarkFollowsSymlinkBeforeDotDot gives the mark of the checkout
// that the file system reaches, not of the folder that cleaning the path
// as text would name.
func TestFindMarkFollowsSymlinkBeforeDotDot(t *testing.T) {
	isolateGit(t)
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	newRepo(t, a, map[string]string{"sub/x": ""})
	newRepo(t, b, nil)
	if err := os.Symlink(filepath.Join(a, "sub"), filepath.Join(b, "link")); err != nil {
		t.Fatal(err)
	}
	_, want, err := FindMark(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	given := b + "/link/.."
	top, got, err := FindMark(context.Background(), given)
	if err != nil || got != want {
		t.Errorf("FindMark(%s) = %q, %v; want %q", given, got, err, want)
	}
	if resolved, _ := filepath.EvalSymlinks(a); top != resolved {
		t.Errorf("FindMark(%s) top = %q, want Git's %q", given, top, resolved)
	}
}

// TestNestedDirsEnds stops at the scan root, also when it is the top
// of the file system.
func TestNestedDirsEnds(t *testing.T) {
	isolateGit(t)
	if got, err := nestedDirs("/", "/plonge-test-missing/a/b"); err != nil || len(got) != 0 {
		t.Errorf("nestedDirs(/) = %q, %v", got, err)
	}
	if got, err := nestedDirs("/", "/"); err != nil || len(got) != 0 {
		t.Errorf("nestedDirs(/, /) = %q, %v", got, err)
	}
	root := t.TempDir()
	write(t, filepath.Join(root, "x", ".git"), "")
	write(t, filepath.Join(root, "x", "y", "z", ".git"), "")
	want := []string{filepath.Join(root, "x"), filepath.Join(root, "x", "y", "z")}
	if got, err := nestedDirs(root, filepath.Join(root, "x", "y", "z", "cache")); err != nil || !slices.Equal(got, want) {
		t.Errorf("nestedDirs = %q, %v; want %q", got, err, want)
	}
}

// TestProtectJoinsAliases scans one checkout given through two paths,
// its own and one through a symlink, as one physical root,
// and applies a pattern for either path, also in Verify.
func TestProtectJoinsAliases(t *testing.T) {
	isolateGit(t)
	srv := filepath.Join(t.TempDir(), "srv")
	app := filepath.Join(srv, "app")
	serviceRepo(t, app)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(srv, alias); err != nil {
		t.Fatal(err)
	}
	viaAlias := filepath.Join(alias, "app")
	physical, spellings, _ := ResolveRoots([]string{app, viaAlias})
	realApp, err := filepath.EvalSymlinks(app)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(physical, []string{realApp}) || !slices.Contains(spellings, Spelling{Path: realApp, As: viaAlias, Root: true}) {
		t.Fatalf("ResolveRoots = %q, %+v", physical, spellings)
	}
	scan := func(patterns ...string) []Root {
		r := rules.Default()
		r.Protect = patterns
		return Run(context.Background(), physical, r, spellings)
	}

	roots := scan(viaAlias)
	if len(roots) != 1 || len(roots[0].Candidates) != 0 || len(roots[0].Protected) != 1 {
		t.Fatalf("roots %+v", roots)
	}
	got := roots[0].Protected[0]
	if got.Repository != realApp || got.Pattern != viaAlias || got.Caches != 2 || !slices.Contains(got.Spellings, viaAlias) {
		t.Errorf("protected %+v", got)
	}

	// Verify applies a pattern for the alias, read just before deletion.
	roots = scan()
	Measure(context.Background(), roots)
	if len(roots[0].Candidates) != 2 {
		t.Fatalf("candidates %+v", roots[0].Candidates)
	}
	c := roots[0].Candidates[0]
	if reason, err := Verify(context.Background(), realApp, c); err != nil || reason != "" {
		t.Fatalf("unprotected: reason %q, err %v", reason, err)
	}
	reason, err := VerifyWith(context.Background(), realApp, c, func() ([]string, error) { return []string{viaAlias}, nil })
	if err != nil || reason != "protected: protect lists "+viaAlias {
		t.Errorf("pattern on the alias in Verify: reason %q, err %v", reason, err)
	}
}

func TestResolveRootsDeduplicates(t *testing.T) {
	srv := filepath.Join(t.TempDir(), "srv")
	if err := os.MkdirAll(filepath.Join(srv, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(srv, alias); err != nil {
		t.Fatal(err)
	}
	realSrv, err := filepath.EvalSymlinks(srv)
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	physical, spellings, failed := ResolveRoots([]string{alias, srv, alias + "/", missing})
	if len(failed) != 0 {
		t.Errorf("failed %+v", failed)
	}
	want := []string{missing, realSrv}
	slices.Sort(want)
	if !slices.Equal(physical, want) {
		t.Errorf("physical %q, want %q", physical, want)
	}
	if !slices.Contains(spellings, Spelling{Path: realSrv, As: alias, Root: true}) {
		t.Errorf("spellings %+v lack %s for %s", spellings, alias, realSrv)
	}
	for _, sp := range spellings {
		if sp.As == sp.Path {
			t.Errorf("spelling %+v names its own path", sp)
		}
	}
}

// spellingTree makes srv/app/docs, a symlink srv/app/manual to docs,
// a symlink alias to srv, and a symlink other/docs to srv/app/docs,
// and returns the physical srv and the folder that holds them.
func spellingTree(t *testing.T) (dir, srv string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv = filepath.Join(dir, "srv")
	if err := os.MkdirAll(filepath.Join(srv, "app", "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{
		filepath.Join(srv, "app", "manual"): "docs",
		filepath.Join(dir, "alias"):         srv,
		filepath.Join(dir, "other", "docs"): filepath.Join(srv, "app", "docs"),
	}
	for link, target := range links {
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	return dir, srv
}

func checkSpellings(t *testing.T, path string, spellings []Spelling, want ...string) {
	t.Helper()
	got, err := spellingsOf(path, spellings)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("spellingsOf(%s) = %q, %v; want %q", path, got, err, want)
	}
}

func TestSpellingsOfRootAtOrAbove(t *testing.T) {
	dir, srv := spellingTree(t)
	alias := filepath.Join(dir, "alias")
	spellings := []Spelling{{Path: srv, As: alias}}
	checkSpellings(t, srv, spellings, alias)
	checkSpellings(t, filepath.Join(srv, "app"), spellings, filepath.Join(alias, "app"))
}

func TestSpellingsOfRootInside(t *testing.T) {
	dir, srv := spellingTree(t)
	docs := filepath.Join(srv, "app", "docs")
	spellings := []Spelling{{Path: docs, As: filepath.Join(dir, "alias", "app", "docs")}}
	checkSpellings(t, filepath.Join(srv, "app"), spellings, filepath.Join(dir, "alias", "app"))
}

// TestSpellingsOfRootThroughRenamedChild maps a root given as
// alias/app/manual, which is srv/app/docs, back to alias/app for srv/app,
// although the child has another name in each path.
func TestSpellingsOfRootThroughRenamedChild(t *testing.T) {
	dir, srv := spellingTree(t)
	docs := filepath.Join(srv, "app", "docs")
	spellings := []Spelling{{Path: docs, As: filepath.Join(dir, "alias", "app", "manual")}}
	checkSpellings(t, filepath.Join(srv, "app"), spellings, filepath.Join(dir, "alias", "app"))
}

// TestSpellingsOfSkipsUnrelatedAncestors does not take other as a path
// of srv/app because other/docs is a symlink into it.
func TestSpellingsOfSkipsUnrelatedAncestors(t *testing.T) {
	dir, srv := spellingTree(t)
	docs := filepath.Join(srv, "app", "docs")
	spellings := []Spelling{{Path: docs, As: filepath.Join(dir, "other", "docs")}}
	checkSpellings(t, filepath.Join(srv, "app"), spellings)
}

// TestSpellingsOfFailsClosed reports an error when it cannot compare
// a folder of a given root, and a pattern then protects the checkout.
func TestSpellingsOfFailsClosed(t *testing.T) {
	isolateGit(t)
	_, srv := spellingTree(t)
	docs := filepath.Join(srv, "app", "docs")
	spellings := []Spelling{{Path: docs, As: filepath.Join(srv, "gone", "docs")}}
	if _, err := spellingsOf(filepath.Join(srv, "app"), spellings); err == nil {
		t.Fatal("no error for a given root that cannot be read")
	}
	app := filepath.Join(srv, "app")
	run(t, app, "init", "-q")
	write(t, filepath.Join(app, ".gitignore"), "node_modules/\n")
	write(t, filepath.Join(app, "node_modules", "x.js"), "")
	r := rules.Default()
	r.Protect = []string{"/nothing/matches"}
	roots := Run(context.Background(), []string{app}, r, spellings)
	if len(roots[0].Candidates) != 0 || len(roots[0].Protected) != 1 || !strings.Contains(roots[0].Protected[0].Error, "cannot find every path") {
		t.Errorf("candidates %+v, protected %+v", roots[0].Candidates, roots[0].Protected)
	}
	// Without patterns, no path can matter.
	r.Protect = nil
	if roots := Run(context.Background(), []string{app}, r, spellings); len(roots[0].Candidates) != 1 {
		t.Errorf("without patterns: candidates %+v, protected %+v", roots[0].Candidates, roots[0].Protected)
	}
}

// TestVerifyListsSwiftPMCheckoutsAgain refuses a cache when a dependency
// checkout appears under a new name after the rules are read again,
// and reads the rules only after the SwiftPM walk.
func TestVerifyListsSwiftPMCheckoutsAgain(t *testing.T) {
	isolateGit(t)
	p := newSwiftPackage(t, ".build", "")
	roots := []Root{detect(t, p.root)}
	Measure(context.Background(), roots)
	if len(roots[0].Candidates) != 1 {
		t.Fatalf("candidates %+v, refused %+v", roots[0].Candidates, roots[0].Refused)
	}
	c := roots[0].Candidates[0]

	var steps []string
	verifyStep = func(step string) { steps = append(steps, step) }
	t.Cleanup(func() { verifyStep = func(string) {} })
	addMarked := func() ([]string, error) {
		steps = append(steps, "patterns")
		dep2 := filepath.Join(filepath.Dir(p.checkout), "dep2")
		run(t, filepath.Dir(dep2), "clone", "-q", "--shared", "--no-checkout", p.mirror, dep2)
		run(t, dep2, "checkout", "-q", "--detach", p.pinned)
		mark(t, dep2, "")
		return nil, nil
	}
	reason, err := VerifyWith(context.Background(), p.root, c, addMarked)
	if err != nil || reason != "its SwiftPM checkouts changed after the scan" {
		t.Errorf("reason %q, err %v", reason, err)
	}
	if want := []string{"guard", "reload", "patterns"}; !slices.Equal(steps, want) {
		t.Errorf("steps %q, want %q: the rules must be read after the SwiftPM walk", steps, want)
	}
}

// TestVerifyRefusesChangedSwiftPMCheckout refuses a SwiftPM cache whose
// dependency checkout is replaced at the same path, or removed, after the scan,
// even when the new checkout would pass the clone checks.
func TestVerifyRefusesChangedSwiftPMCheckout(t *testing.T) {
	isolateGit(t)
	for name, change := range map[string]func(t *testing.T, p swiftPackage){
		"replaced": func(t *testing.T, p swiftPackage) {
			if err := os.Rename(p.checkout, filepath.Join(t.TempDir(), "old")); err != nil {
				t.Fatal(err)
			}
			run(t, filepath.Dir(p.checkout), "clone", "-q", "--shared", "--no-checkout", p.mirror, p.checkout)
			run(t, p.checkout, "checkout", "-q", "--detach", p.pinned)
		},
		"removed": func(t *testing.T, p swiftPackage) {
			if err := os.RemoveAll(p.checkout); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newSwiftPackage(t, ".build", "")
			roots := []Root{detect(t, p.root)}
			Measure(context.Background(), roots)
			if len(roots[0].Candidates) != 1 {
				t.Fatalf("candidates %+v, refused %+v", roots[0].Candidates, roots[0].Refused)
			}
			c := roots[0].Candidates[0]
			if reason, err := Verify(context.Background(), p.root, c); err != nil || reason != "" {
				t.Fatalf("before: reason %q, err %v", reason, err)
			}
			change(t, p)
			if reason, err := Verify(context.Background(), p.root, c); err != nil || reason != "its SwiftPM checkouts changed after the scan" {
				t.Errorf("reason %q, err %v", reason, err)
			}
		})
	}
}

// aliasedVenv makes a repository at srv/app with an ignored .venv,
// and a symlink alias to srv, and returns the physical app,
// the app through the alias, and the spellings of a scan of both.
func aliasedVenv(t *testing.T) (app, viaAlias string, physical []string, spellings []Spelling) {
	t.Helper()
	isolateGit(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app = filepath.Join(dir, "srv", "app")
	newRepo(t, app, map[string]string{".gitignore": ".venv/\n"})
	write(t, filepath.Join(app, ".venv", "bin", "python"), "")
	if err := os.Symlink(filepath.Join(dir, "srv"), filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	viaAlias = filepath.Join(dir, "alias", "app")
	physical, spellings, _ = ResolveRoots([]string{viaAlias})
	return app, viaAlias, physical, spellings
}

// TestRefuseUsedThroughAlias refuses a cache that a process names
// only through the path of a root given through a symlink.
func TestRefuseUsedThroughAlias(t *testing.T) {
	app, viaAlias, physical, spellings := aliasedVenv(t)
	roots := Run(context.Background(), physical, rules.Default(), spellings)
	if len(roots) != 1 || roots[0].Path != app || len(roots[0].Candidates) != 1 {
		t.Fatalf("roots %+v", roots)
	}
	named := filepath.Join(viaAlias, ".venv", "bin", "python")
	insp := &fakeInspector{snap: &procs.Snapshot{Processes: []procs.Process{
		{PID: 4312, Name: "python3.12", Files: []procs.File{{Use: procs.UseArgs, Path: named}}},
	}}}
	RefuseUsed(context.Background(), roots, insp)
	if len(roots[0].Candidates) != 0 || len(roots[0].Refused) != 1 || roots[0].Refused[0].Path != filepath.Join(app, ".venv") ||
		!strings.Contains(roots[0].Refused[0].Reason, "in use by python3.12 (PID 4312)") {
		t.Errorf("candidates %+v, refused %+v", roots[0].Candidates, roots[0].Refused)
	}
}

// TestCandidatePaths gives the physical path of a cache and its path
// through each given root.
func TestCandidatePaths(t *testing.T) {
	app, viaAlias, physical, spellings := aliasedVenv(t)
	roots := Run(context.Background(), physical, rules.Default(), spellings)
	got, err := roots[0].Candidates[0].Paths()
	want := []string{filepath.Join(app, ".venv"), filepath.Join(viaAlias, ".venv")}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("Paths() = %q, %v; want %q", got, err, want)
	}
}

// TestProtectJoinsCandidatesOfOneCache keeps a cache in every root
// when the chain of checkouts that one root found for it is protected,
// even when another root found other checkouts around it.
func TestProtectJoinsCandidatesOfOneCache(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache")
	if err := os.Mkdir(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	markFile := filepath.Join(dir, "mark")
	write(t, markFile, "")
	marked := &checkout{dir: "/a", top: "/a", mark: markFile}
	plain := &checkout{dir: "/b", top: "/b", mark: filepath.Join(dir, "no-mark")}
	roots := []Root{
		{Path: "/a", Candidates: []Candidate{{Path: cache, guards: []*checkout{marked}}}},
		{Path: "/b", Candidates: []Candidate{{Path: cache, guards: []*checkout{plain}}}},
	}
	Protect(roots, nil, nil)
	for _, r := range roots {
		if len(r.Candidates) != 0 {
			t.Errorf("%s keeps candidates %+v", r.Path, r.Candidates)
		}
	}
	var got []Protection
	for _, r := range roots {
		got = AddProtected(got, r.Protected...)
	}
	caches := 0
	for _, p := range got {
		caches += p.Caches
	}
	if caches != 1 {
		t.Errorf("protected %+v, want the cache counted once", got)
	}
}

// TestCaseInsensitiveRootsKeepProtectedCache scans a marked checkout and
// a checkout nested in it through a path that differs only in case,
// on a file system that ignores case, and keeps the nested cache.
func TestCaseInsensitiveRootsKeepProtectedCache(t *testing.T) {
	isolateGit(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outer := filepath.Join(dir, "Outer")
	serviceRepo(t, outer)
	if _, err := os.Stat(filepath.Join(dir, "outer")); err != nil {
		t.Skip("the file system does not ignore case")
	}
	inner := filepath.Join(outer, "inner")
	serviceRepo(t, inner)
	mark(t, outer, "")
	physical, spellings, _ := ResolveRoots([]string{outer, filepath.Join(dir, "outer", "inner")})
	roots := Run(context.Background(), physical, rules.Default(), spellings)
	for _, r := range roots {
		if len(r.Candidates) != 0 {
			t.Errorf("%s keeps candidates %+v", r.Path, r.Candidates)
		}
	}
}

// TestDetectRefusesUnderUnusableOuterCheckout scans a checkout nested in a
// folder whose .git entry Git cannot use, and keeps its caches,
// because that folder might be a protected checkout.
func TestDetectRefusesUnderUnusableOuterCheckout(t *testing.T) {
	isolateGit(t)
	outer := filepath.Join(t.TempDir(), "outer")
	write(t, filepath.Join(outer, ".git"), "gitdir: /plonge-test-missing\n")
	inner := filepath.Join(outer, "inner")
	serviceRepo(t, inner)
	r := rules.Default()
	roots := Run(context.Background(), []string{outer, inner}, r, nil)
	if !strings.HasPrefix(roots[0].Skipped, "cannot tell whether it is in a Git work tree") {
		t.Errorf("outer skipped %q", roots[0].Skipped)
	}
	got := roots[1]
	if len(got.Candidates) != 0 || len(got.Protected) != 1 || !strings.Contains(got.Protected[0].Error, outer) {
		t.Errorf("inner: candidates %+v, protected %+v", got.Candidates, got.Protected)
	}
}

// TestDetectRefusesNestedGitThatGitDoesNotUse keeps a cache below a folder
// with a .git entry that Git does not take as a checkout there.
func TestDetectRefusesNestedGitThatGitDoesNotUse(t *testing.T) {
	isolateGit(t)
	root := filepath.Join(t.TempDir(), "app")
	newRepo(t, root, map[string]string{".gitignore": "node_modules/\n"})
	if err := os.MkdirAll(filepath.Join(root, "sub", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "sub", "node_modules", "x.js"), "")
	got := detect(t, root)
	if len(got.Candidates) != 0 || len(got.Protected) != 1 || !strings.Contains(got.Protected[0].Error, "Git does not use") {
		t.Errorf("candidates %+v, protected %+v", got.Candidates, got.Protected)
	}
}
