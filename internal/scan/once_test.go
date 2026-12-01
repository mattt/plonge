package scan

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mattt/plonge/internal/rules"
)

// TestOnePerCacheMeasuresOnce keeps one copy of a cache that two roots
// reach by two paths to one folder, so it is measured and totaled once,
// and keeps it in the busier root.
func TestOnePerCacheMeasuresOnce(t *testing.T) {
	upper, lower := caseTwins(t)
	physical, spellings, _ := ResolveRoots([]string{upper, lower})
	roots := Run(context.Background(), physical, rules.Default(), spellings)
	if len(roots) != 2 || len(roots[0].Candidates)+len(roots[1].Candidates) != 2 {
		t.Fatalf("roots %+v", roots)
	}
	roots[1].Busy = true
	OnePerCache(roots)
	if len(roots[0].Candidates) != 0 || len(roots[1].Candidates) != 1 {
		t.Fatalf("candidates %+v and %+v, want one, in the busy root", roots[0].Candidates, roots[1].Candidates)
	}
	sizes := Measure(context.Background(), roots)
	if len(sizes[1]) != 1 || sizes[1][0] <= 0 {
		t.Errorf("sizes %v, want one positive size", sizes)
	}
}

// TestProtectCountsCacheOnceThroughTwoPaths protects a cache that two roots
// reach by two paths to one folder, and counts it once, as one cache.
func TestProtectCountsCacheOnceThroughTwoPaths(t *testing.T) {
	upper, lower := caseTwins(t)
	mark(t, upper, "")
	physical, spellings, _ := ResolveRoots([]string{upper, lower})
	roots := Run(context.Background(), physical, rules.Default(), spellings)
	var got []Protection
	for _, r := range roots {
		if len(r.Candidates) != 0 {
			t.Errorf("%s keeps candidates %+v", r.Path, r.Candidates)
		}
		got = AddProtected(got, r.Protected...)
	}
	if len(got) != 1 || got[0].Caches != 1 {
		t.Errorf("protected %+v, want one checkout with one cache", got)
	}
}

// TestVerifyRediscoversEveryChain refuses a deletion when the checkout
// that another root found around the same cache is replaced after the scan.
func TestVerifyRediscoversEveryChain(t *testing.T) {
	isolateGit(t)
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	serviceRepo(t, a)
	serviceRepo(t, b)
	roots := []Root{detect(t, a)}
	Measure(context.Background(), roots)
	c := roots[0].Candidates[0]
	other, why := buildChain(context.Background(), b, filepath.Join(b, ".venv"))
	if why != "" {
		t.Fatal(why)
	}
	c.chains = []observedChain{{root: a, path: c.Path, guards: c.guards}, {root: b, path: filepath.Join(b, ".venv"), guards: other}}
	if reason, err := Verify(context.Background(), a, c); err != nil || reason != "" {
		t.Fatalf("before: reason %q, err %v", reason, err)
	}
	if err := os.Rename(filepath.Join(b, ".git"), filepath.Join(t.TempDir(), "old.git")); err != nil {
		t.Fatal(err)
	}
	run(t, b, "init", "-q")
	if reason, err := Verify(context.Background(), a, c); err != nil || reason != "its checkouts changed after the scan" {
		t.Errorf("after: reason %q, err %v", reason, err)
	}
}

// TestOnePerCachePrefersUnknownActivity keeps a copy in a root with unknown
// activity over one in a root with old activity.
func TestOnePerCachePrefersUnknownActivity(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache")
	if err := os.Mkdir(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	roots := []Root{
		{Path: "/old", LastActivity: time.Now().Add(-72 * time.Hour), Candidates: []Candidate{{Path: cache}}},
		{Path: "/unknown", Candidates: []Candidate{{Path: cache}}},
	}
	OnePerCache(roots)
	if len(roots[0].Candidates) != 0 || len(roots[1].Candidates) != 1 {
		t.Errorf("candidates %+v and %+v", roots[0].Candidates, roots[1].Candidates)
	}
}
