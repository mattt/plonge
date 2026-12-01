package scan

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattt/plonge/internal/procs"
	"github.com/mattt/plonge/internal/rules"
)

// damageHEAD makes Git unable to use the checkout at dir,
// so that Git in dir answers with the checkout around it.
func damageHEAD(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("not a ref\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestDetectKeepsCacheOfDamagedCheckout scans from a marked checkout
// whose HEAD is damaged, nested in another checkout, and keeps its cache:
// Git answers with the outer checkout, but the .git entry at the root counts.
func TestDetectKeepsCacheOfDamagedCheckout(t *testing.T) {
	isolateGit(t)
	outer := filepath.Join(t.TempDir(), "outer")
	newRepo(t, outer, map[string]string{".gitignore": ".venv/\nnode_modules/\n"})
	inner := filepath.Join(outer, "inner")
	serviceRepo(t, inner)
	mark(t, inner, "")
	damageHEAD(t, inner)
	got := detect(t, inner)
	if len(got.Candidates) != 0 || len(got.Protected) != 1 || !strings.Contains(got.Protected[0].Error, inner) {
		t.Errorf("candidates %+v, protected %+v", got.Candidates, got.Protected)
	}
}

// TestVerifyKeepsCacheOfCheckoutDamagedAfterScan marks a checkout and
// damages its HEAD after the scan, and Verify keeps the cache.
func TestVerifyKeepsCacheOfCheckoutDamagedAfterScan(t *testing.T) {
	isolateGit(t)
	outer := filepath.Join(t.TempDir(), "outer")
	newRepo(t, outer, map[string]string{".gitignore": ".venv/\nnode_modules/\n"})
	inner := filepath.Join(outer, "inner")
	serviceRepo(t, inner)
	roots := []Root{detect(t, inner)}
	Measure(context.Background(), roots)
	if len(roots[0].Candidates) != 2 {
		t.Fatalf("candidates %+v, refused %+v", roots[0].Candidates, roots[0].Refused)
	}
	mark(t, inner, "")
	damageHEAD(t, inner)
	for _, c := range roots[0].Candidates {
		if reason, err := Verify(context.Background(), inner, c); err == nil && reason == "" {
			t.Errorf("%s: Verify allows the deletion", c.Path)
		}
	}
}

// selfLinkTree makes srv/app as a repository with an ignored node_modules,
// srv/app/docs, a symlink srv/app/self to ".", and a symlink alias to srv.
func selfLinkTree(t *testing.T) (dir, app string) {
	t.Helper()
	isolateGit(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app = filepath.Join(dir, "srv", "app")
	newRepo(t, app, map[string]string{".gitignore": "node_modules/\nself\n", "docs/index.md": ""})
	write(t, filepath.Join(app, "node_modules", "x.js"), "")
	if err := os.Symlink(".", filepath.Join(app, "self")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "srv"), filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	return dir, app
}

// TestProtectKeepsEveryAncestorSpelling protects srv/app by a pattern for
// alias/app when the only root through alias is alias/app/self/docs,
// whose folder alias/app/self is also srv/app.
func TestProtectKeepsEveryAncestorSpelling(t *testing.T) {
	dir, app := selfLinkTree(t)
	pattern := filepath.Join(dir, "alias", "app")
	physical, spellings, _ := ResolveRoots([]string{app, filepath.Join(dir, "alias", "app", "self", "docs")})
	r := rules.Default()
	r.Protect = []string{pattern}
	roots := Run(context.Background(), physical, r, spellings)
	if len(roots[0].Candidates) != 0 || len(roots[0].Protected) != 1 || roots[0].Protected[0].Pattern != pattern {
		t.Errorf("candidates %+v, protected %+v", roots[0].Candidates, roots[0].Protected)
	}
}

// TestProtectKeepsSpellingAboveSymlinkLoop keeps srv/app when a root given
// below alias/app cannot be resolved because of a symlink loop.
func TestProtectKeepsSpellingAboveSymlinkLoop(t *testing.T) {
	dir, app := selfLinkTree(t)
	loop := filepath.Join(app, "loop")
	if err := os.Symlink("loop", loop); err != nil {
		t.Fatal(err)
	}
	pattern := filepath.Join(dir, "alias", "app")
	physical, spellings, failed := ResolveRoots([]string{app, filepath.Join(dir, "alias", "app", "loop", "x")})
	if len(failed) != 1 {
		t.Errorf("failed %+v, want the root below the loop", failed)
	}
	r := rules.Default()
	r.Protect = []string{pattern}
	roots := Run(context.Background(), physical, r, spellings)
	if len(roots[0].Candidates) != 0 || len(roots[0].Protected) != 1 {
		t.Errorf("candidates %+v, protected %+v", roots[0].Candidates, roots[0].Protected)
	}
}

// caseTwins makes a repository with an ignored .venv at dir/App and
// returns its path in that case and in lower case, or skips the test
// when the file system does not ignore case.
func caseTwins(t *testing.T) (upper, lower string) {
	t.Helper()
	isolateGit(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	upper, lower = filepath.Join(dir, "App"), filepath.Join(dir, "app")
	newRepo(t, upper, map[string]string{".gitignore": ".venv/\n"})
	write(t, filepath.Join(upper, ".venv", "bin", "python"), "#!/bin/sh\n")
	if _, err := os.Stat(lower); err != nil {
		t.Skip("the file system does not ignore case")
	}
	return upper, lower
}

// TestRefuseUsedJoinsCopiesOfOneCache refuses both copies of a cache that
// two roots reach in different case, when a process names only one of them.
func TestRefuseUsedJoinsCopiesOfOneCache(t *testing.T) {
	upper, lower := caseTwins(t)
	physical, spellings, _ := ResolveRoots([]string{upper, lower})
	roots := Run(context.Background(), physical, rules.Default(), spellings)
	if len(roots) != 2 {
		t.Fatalf("roots %+v, want one for each case", roots)
	}
	insp := &fakeInspector{snap: &procs.Snapshot{Processes: []procs.Process{
		{PID: 4312, Name: "python3.12", Files: []procs.File{{Use: procs.UseArgs, Path: filepath.Join(lower, ".venv", "bin", "python")}}},
	}}}
	RefuseUsed(context.Background(), roots, insp)
	for _, r := range roots {
		if len(r.Candidates) != 0 || len(r.Refused) != 1 {
			t.Errorf("%s: candidates %+v, refused %+v", r.Path, r.Candidates, r.Refused)
		}
	}
}
