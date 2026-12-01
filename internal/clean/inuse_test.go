package clean

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattt/plonge/internal/procs"
	"github.com/mattt/plonge/internal/rules"
	"github.com/mattt/plonge/internal/scan"
)

// fakeInspector returns a fixed snapshot or error and counts its calls.
type fakeInspector struct {
	snap  *procs.Snapshot
	err   error
	calls int
}

func (f *fakeInspector) Snapshot(context.Context) (*procs.Snapshot, error) {
	f.calls++
	return f.snap, f.err
}

// TestInUseStopsDeletion starts a process in .venv after the scan.
func TestInUseStopsDeletion(t *testing.T) {
	root := repoWith(t)
	roots, sizes := scanOne(t, root)
	venv := filepath.Join(root, ".venv")
	insp := &fakeInspector{snap: &procs.Snapshot{Processes: []procs.Process{
		{PID: 4312, Name: "python3.12", Files: []procs.File{{Use: procs.UseArgs, Path: filepath.Join(venv, "bin", "python")}}},
	}}}
	opts := quietOpts(true)
	opts.InUse = InUsePathsChecker(context.Background(), insp, time.Now)
	res := Run(context.Background(), roots, sizes, opts)
	if res.Skipped != 1 || res.Failed != 0 || insp.calls != 1 {
		t.Fatalf("%d calls, result = %+v", insp.calls, res)
	}
	for _, it := range res.Items {
		switch it.Path {
		case venv:
			if it.Status != Skipped || it.Reason != "in use by python3.12 (PID 4312), whose command line names bin/python" {
				t.Errorf(".venv: %+v", it)
			}
		default:
			if it.Status != Deleted {
				t.Errorf("%s: %+v", it.Path, it)
			}
		}
	}
	if !exists(venv) || exists(filepath.Join(root, "node_modules")) {
		t.Errorf(".venv exists %v, node_modules exists %v", exists(venv), exists(filepath.Join(root, "node_modules")))
	}
}

func TestInUseErrorSkipsEveryCache(t *testing.T) {
	root := repoWith(t)
	roots, sizes := scanOne(t, root)
	opts := quietOpts(true)
	opts.InUse = InUsePathsChecker(context.Background(), &fakeInspector{err: errors.New("lsof failed: exit status 1")}, time.Now)
	res := Run(context.Background(), roots, sizes, opts)
	if res.Skipped != 2 {
		t.Fatalf("result = %+v", res)
	}
	for _, it := range res.Items {
		if it.Reason != "cannot list processes: lsof failed: exit status 1" || !exists(it.Path) {
			t.Errorf("%+v, exists %v", it, exists(it.Path))
		}
	}
}

func TestInUseCheckerRefreshes(t *testing.T) {
	insp := &fakeInspector{snap: &procs.Snapshot{}}
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	check := InUseChecker(context.Background(), insp, func() time.Time { return now })
	steps := []struct {
		after time.Duration
		calls int
	}{
		{0, 1},
		{5 * time.Second, 1},
		{5 * time.Second, 1}, // exactly SnapshotAge old
		{time.Second, 2},
		{9 * time.Second, 2},
	}
	for i, s := range steps {
		now = now.Add(s.after)
		if reason := check("/code/app/.venv"); reason != "" {
			t.Errorf("step %d: reason %q", i, reason)
		}
		if insp.calls != s.calls {
			t.Errorf("step %d: %d calls, want %d", i, insp.calls, s.calls)
		}
	}
	insp.err = errors.New("ps is not installed")
	now = now.Add(time.Minute)
	if reason := check("/code/app/.venv"); !strings.Contains(reason, "ps is not installed") {
		t.Errorf("reason after a failed snapshot: %q", reason)
	}
}

// TestInUseThroughAliasStopsDeletion skips a cache at deletion when a
// process names it only through the path of a root given through a symlink.
func TestInUseThroughAliasStopsDeletion(t *testing.T) {
	isolateGit(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(dir, "srv", "app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, app, "init", "-q")
	write(t, filepath.Join(app, ".gitignore"), ".venv/\n")
	git(t, app, "add", ".")
	git(t, app, "commit", "-q", "-m", "init")
	write(t, filepath.Join(app, ".venv", "bin", "python"), "x")
	if err := os.Symlink(filepath.Join(dir, "srv"), filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	viaAlias := filepath.Join(dir, "alias", "app")
	physical, spellings, _ := scan.ResolveRoots([]string{viaAlias})
	roots := scan.Run(context.Background(), physical, rules.Default(), spellings)
	sizes := scan.Measure(context.Background(), roots)
	if len(roots[0].Candidates) != 1 {
		t.Fatalf("candidates %+v", roots[0].Candidates)
	}
	// The process starts after the scan, so only the check at deletion sees it.
	insp := &fakeInspector{snap: &procs.Snapshot{Processes: []procs.Process{
		{PID: 4312, Name: "python3.12", Files: []procs.File{{Use: procs.UseArgs, Path: filepath.Join(viaAlias, ".venv", "bin", "python")}}},
	}}}
	opts := quietOpts(true)
	opts.InUse = InUsePathsChecker(context.Background(), insp, time.Now)
	res := Run(context.Background(), roots, sizes, opts)
	if res.Skipped != 1 || !strings.HasPrefix(res.Items[0].Reason, "in use by python3.12 (PID 4312)") {
		t.Errorf("result %+v", res)
	}
	if !exists(filepath.Join(app, ".venv")) {
		t.Error("the cache is gone")
	}
}
