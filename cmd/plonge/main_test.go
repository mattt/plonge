package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mattt/plonge/internal/report"
)

// binDir is the only directory on PATH during a test.
// It holds Git and fake tools, so that no test can run a real tool
// other than lsof and ps, which the process check finds in the system
// directories on macOS, and which only read the process list.
func binDir(t *testing.T) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(git, filepath.Join(dir, "git")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// setup gives the command a temporary home, mise state, and Git configuration,
// and replaces PATH.
func setup(t *testing.T) (home string) {
	t.Helper()
	t.Setenv("PATH", binDir(t))
	// Plonge reports physical paths, so give it a home without symlinks,
	// as the temporary directory on macOS is not.
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	// The tmpdir rule must never see the real temporary directory.
	tmp := filepath.Join(home, "tmp")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	// Keep the tmpdir rule out of the real /tmp, where it reads claude-<uid>.
	t.Setenv("CLAUDE_CODE_TMPDIR", tmp)
	for _, name := range []string{"MISE_STATE_DIR", "MISE_CONFIG_DIR", "MISE_GLOBAL_CONFIG_FILE", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(name, "")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// Variables from a calling Git, such as a hook, would point the test's
	// own Git commands at another repository.
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
		"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_PREFIX"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	return home
}

func mkfile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
}

func TestScanJSON(t *testing.T) {
	home := setup(t)
	project := filepath.Join(home, "code", "app")
	gitInit(t, project)
	mkfile(t, filepath.Join(project, "mise.toml"), "")
	mkfile(t, filepath.Join(project, ".gitignore"), "node_modules/\n.cache/\n")
	mkfile(t, filepath.Join(project, "node_modules", "x.js"), "x")
	mkfile(t, filepath.Join(project, ".cache", "y"), "y")
	extra := filepath.Join(home, "extra")
	mkfile(t, filepath.Join(extra, "node_modules", "z.js"), "")

	tracked := filepath.Join(home, "state", "mise", "tracked-configs")
	if err := os.MkdirAll(tracked, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"app":    filepath.Join(project, "mise.toml"),
		"broken": filepath.Join(home, "gone", "mise.toml"),
	} {
		if err := os.Symlink(target, filepath.Join(tracked, name)); err != nil {
			t.Fatal(err)
		}
	}
	// A user rule adds .cache.
	mkfile(t, filepath.Join(home, "config", "plonge", "rules.toml"), "names = [\".cache\"]\n")

	var stdout, stderr bytes.Buffer
	t.Setenv("GIT_CEILING_DIRECTORIES", home)
	code := run([]string{"scan", "--json", "--root", extra}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var got struct {
		Caches []struct {
			Path, Project, Rule string
		} `json:"caches"`
		Totals struct {
			Caches int `json:"caches"`
		} `json:"totals"`
		Roots        int `json:"roots"`
		SkippedRoots []struct {
			Path string `json:"path"`
		} `json:"skipped_roots"`
		BrokenLinks int `json:"broken_links"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("%v\n%s", err, stdout.String())
	}
	rules := map[string]string{}
	for _, c := range got.Caches {
		if c.Project != project {
			t.Errorf("cache %s has project %s", c.Path, c.Project)
		}
		rules[strings.TrimPrefix(c.Path, project+"/")] = c.Rule
	}
	if len(rules) != 2 || rules["node_modules"] != "node_modules" || rules[".cache"] != ".cache" {
		t.Errorf("caches = %v", rules)
	}
	if got.Roots != 2 || len(got.SkippedRoots) != 1 || got.SkippedRoots[0].Path != extra || got.BrokenLinks != 1 {
		t.Errorf("roots %d, skipped %v, broken %d", got.Roots, got.SkippedRoots, got.BrokenLinks)
	}
}

func TestScanTable(t *testing.T) {
	home := setup(t)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"scan", "--no-mise", "--root", home}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Total: 0 B in 0 caches") {
		t.Errorf("output:\n%s", stdout.String())
	}
}

// quietRepo makes a repository with an ignored node_modules and no commits,
// so that its activity is old once HEAD's time is moved back.
func quietRepo(t *testing.T, dir string) {
	t.Helper()
	gitInit(t, dir)
	mkfile(t, filepath.Join(dir, ".gitignore"), "node_modules/\n")
	mkfile(t, filepath.Join(dir, "node_modules", "x.js"), "x")
	old := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, ".git", "HEAD"), old, old); err != nil {
		t.Fatal(err)
	}
}

func TestClean(t *testing.T) {
	home := setup(t)
	t.Setenv("GIT_CEILING_DIRECTORIES", home)
	project := filepath.Join(home, "code", "app")
	quietRepo(t, project)
	cache := filepath.Join(project, "node_modules")

	var stdout, stderr bytes.Buffer
	args := []string{"clean", "--no-mise", "--root", project}
	if code := run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"~/code/app/node_modules", "would delete", "Selected size:", "in 1 cache", "Dry run"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Free space on ~") {
		t.Errorf("the dry run reports a change in free space:\n%s", out)
	}
	if _, err := os.Stat(cache); err != nil {
		t.Fatalf("the dry run touched the cache: %v", err)
	}

	stdout.Reset()
	if code := run(append(args, "--apply"), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if out := stdout.String(); !strings.Contains(out, "Estimated freed: ") || !strings.Contains(out, "Free space on ~") {
		t.Errorf("output:\n%s", out)
	}
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Errorf("the cache is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(project, ".gitignore")); err != nil {
		t.Errorf("a project file is gone: %v", err)
	}
}

func TestCleanRefusesNestedRepository(t *testing.T) {
	home := setup(t)
	t.Setenv("GIT_CEILING_DIRECTORIES", home)
	project := filepath.Join(home, "code", "app")
	quietRepo(t, project)
	dep := filepath.Join(project, "node_modules", "dep")
	gitInit(t, dep)

	args := []string{"--no-mise", "--root", project}
	var stdout, stderr bytes.Buffer
	if code := run(append([]string{"scan"}, args...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	want := "Refused ~/code/app/node_modules: contains a Git repository at dep"
	if out := stdout.String(); !strings.Contains(out, want) || !strings.Contains(out, "Total: 0 B in 0 caches") {
		t.Errorf("scan output lacks %q:\n%s", want, out)
	}

	stdout.Reset()
	if code := run(append([]string{"clean", "--apply", "--json"}, args...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var got struct {
		Items   []struct{ Path string }
		Refused []struct{ Path, Project, Rule, Reason string }
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("%v\n%s", err, stdout.String())
	}
	if len(got.Items) != 0 || len(got.Refused) != 1 || got.Refused[0].Rule != "node_modules" {
		t.Errorf("result %+v", got)
	}
	if _, err := os.Stat(filepath.Join(dep, ".git")); err != nil {
		t.Errorf("the nested repository is gone: %v", err)
	}
}

func TestCleanActiveAndJSON(t *testing.T) {
	home := setup(t)
	t.Setenv("GIT_CEILING_DIRECTORIES", home)
	project := filepath.Join(home, "app")
	quietRepo(t, project)
	now := time.Now()
	if err := os.Chtimes(filepath.Join(project, ".git", "HEAD"), now, now); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(project, "node_modules")

	var stdout, stderr bytes.Buffer
	args := []string{"clean", "--no-mise", "--root", project, "--json", "--apply"}
	if code := run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var got struct {
		Applied     bool
		NotSelected struct {
			Active struct{ Caches int }
		} `json:"not_selected"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("%v\n%s", err, stdout.String())
	}
	if !got.Applied || got.NotSelected.Active.Caches != 1 {
		t.Errorf("result = %+v", got)
	}
	if _, err := os.Stat(cache); err != nil {
		t.Fatalf("an active cache was deleted: %v", err)
	}

	stdout.Reset()
	if code := run(append(args, "--include-active"), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Errorf("--include-active kept the cache: %v", err)
	}
}

func TestCleanExitsNonZeroOnFailure(t *testing.T) {
	home := setup(t)
	t.Setenv("GIT_CEILING_DIRECTORIES", home)
	project := filepath.Join(home, "app")
	quietRepo(t, project)
	mkfile(t, filepath.Join(project, ".gitignore"), "node_modules/\n")
	mkfile(t, filepath.Join(project, "locked", "node_modules", "y.js"), "y")
	locked := filepath.Join(project, "locked")
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	var stdout, stderr bytes.Buffer
	code := run([]string{"clean", "--no-mise", "--root", project, "--apply"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stdout.String(), "Failed: 1") {
		t.Errorf("exit %d:\n%s%s", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(filepath.Join(project, "node_modules")); !os.IsNotExist(err) {
		t.Errorf("clean stopped at the failure: %v", err)
	}
}

func TestCleanKeepsBusyRootAndReportsSources(t *testing.T) {
	home := setup(t)
	t.Setenv("GIT_CEILING_DIRECTORIES", home)
	project := filepath.Join(home, "app")
	quietRepo(t, project)
	// Paseo writes paths inside the home directory with a leading ~/.
	fakeTool(t, "paseo", `echo '[{"cwd":"~/app","status":"running"}]'`)

	var stdout, stderr bytes.Buffer
	args := []string{"clean", "--no-mise", "--root", project, "--apply", "--include-active"}
	if code := run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"busy project:", "1 cache", "Activity source skipped: claude", "Estimated freed: 0 B"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(project, "node_modules")); err != nil {
		t.Errorf("a cache in a busy root was deleted: %v", err)
	}

	stdout.Reset()
	if code := run([]string{"scan", "--no-mise", "--root", project, "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var rep struct {
		Caches []struct {
			Busy           bool
			Quiet          bool
			ActivitySource string `json:"activity_source"`
		} `json:"caches"`
		Sources []struct{ Name, Status string } `json:"activity_sources"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Caches) != 1 || !rep.Caches[0].Busy || rep.Caches[0].Quiet || rep.Caches[0].ActivitySource != "paseo" {
		t.Errorf("caches = %+v", rep.Caches)
	}
	if len(rep.Sources) != 3 || rep.Sources[2].Name != "processes" {
		t.Errorf("sources = %+v", rep.Sources)
	}
}

// TestCleanKeepsEveryRootWhenPaseoFails checks that the dry run and --apply
// both treat every project as busy when paseo is on PATH but fails.
func TestCleanKeepsEveryRootWhenPaseoFails(t *testing.T) {
	home := setup(t)
	t.Setenv("GIT_CEILING_DIRECTORIES", home)
	project := filepath.Join(home, "app")
	quietRepo(t, project)
	fakeTool(t, "paseo", `echo "no daemon" >&2; exit 1`)

	for _, args := range [][]string{
		{"clean", "--no-mise", "--root", project},
		{"clean", "--no-mise", "--root", project, "--apply", "--include-active"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, stderr.String())
		}
		out := stdout.String()
		for _, want := range []string{
			"busy project:", "1 cache",
			"Activity source failed: paseo (paseo ls failed: no daemon)",
			"Every project counts as busy. Fix paseo, or remove it from PATH for this run.",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%v: output lacks %q:\n%s", args, want, out)
			}
		}
		if strings.Contains(out, "would delete") {
			t.Errorf("%v: a cache was selected:\n%s", args, out)
		}
	}
	if _, err := os.Stat(filepath.Join(project, "node_modules")); err != nil {
		t.Errorf("a cache was deleted while Paseo failed: %v", err)
	}

	var stdout, stderr bytes.Buffer
	args := []string{"clean", "--no-mise", "--root", project, "--json"}
	if code := run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var res struct {
		Items       []struct{} `json:"items"`
		NotSelected struct {
			Busy struct{ Caches int } `json:"busy"`
		} `json:"not_selected"`
		Sources []struct{ Name, Status, Reason string } `json:"activity_sources"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 0 || res.NotSelected.Busy.Caches != 1 {
		t.Errorf("result = %s", stdout.String())
	}
	found := false
	for _, s := range res.Sources {
		if s.Name == "paseo" {
			found = s.Status == "failed" && strings.Contains(s.Reason, "no daemon")
		}
	}
	if !found {
		t.Errorf("sources = %+v", res.Sources)
	}
}

func TestScanTableShowsActivitySource(t *testing.T) {
	home := setup(t)
	t.Setenv("GIT_CEILING_DIRECTORIES", home)
	project := filepath.Join(home, "app")
	quietRepo(t, project)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"scan", "--no-mise", "--root", project}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	for _, want := range []string{"Source", " git ", "Activity source skipped: paseo (paseo is not on PATH)"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, stdout.String())
		}
	}
}

func fakeTool(t *testing.T, name, script string) {
	t.Helper()
	dir := strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0]
	body := "#!/bin/sh\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// fakeGo adds a fake go and returns its build cache, which holds one blob.
// The fake removes the blob when asked to clean the cache.
func fakeGo(t *testing.T, home string) string {
	t.Helper()
	cache := filepath.Join(home, "gocache")
	mkfile(t, filepath.Join(cache, "blob"), strings.Repeat("x", 100_000))
	fakeTool(t, "go", fmt.Sprintf(`case "$*" in
"env GOCACHE") echo %q ;;
"clean -cache") /bin/rm %q/blob ;;
*) exit 9 ;;
esac`, cache, cache))
	return cache
}

func TestScanGlobal(t *testing.T) {
	home := setup(t)
	fakeGo(t, home)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"scan", "--no-mise", "--root", home, "--global"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"Global caches:", "go-build", "~/gocache", "clear", "go clean -cache",
		"Skipped uv: tool not found", "Global total:", "deleted nothing",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	stdout.Reset()
	if code := run([]string{"scan", "--no-mise", "--root", home, "--global", "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var got struct {
		Global []struct {
			ID, Path, Kind, Command, Skipped string
			Bytes                            int64
		} `json:"global"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("%v\n%s", err, stdout.String())
	}
	found := false
	for _, e := range got.Global {
		if e.ID == "go-build" {
			found = e.Path == filepath.Join(home, "gocache") && e.Bytes >= 100_000 && e.Kind == "clear" && e.Skipped == ""
		}
	}
	if !found {
		t.Errorf("global = %+v", got.Global)
	}
}

func TestCleanGlobal(t *testing.T) {
	home := setup(t)
	cache := fakeGo(t, home)
	blob := filepath.Join(cache, "blob")

	var stdout, stderr bytes.Buffer
	if code := run([]string{"clean", "--global"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if out := stdout.String(); !strings.Contains(out, "go clean -cache") || !strings.Contains(out, "--include-clear") ||
		!strings.Contains(out, "Dry run; no cleanup action ran.") {
		t.Errorf("dry run:\n%s", out)
	}

	stdout.Reset()
	if code := run([]string{"clean", "--global", "--apply"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if _, err := os.Stat(blob); err != nil {
		t.Fatalf("a clear rule ran without --include-clear: %v", err)
	}

	stdout.Reset()
	if code := run([]string{"clean", "--global", "--apply", "--include-clear"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if _, err := os.Stat(blob); !os.IsNotExist(err) {
		t.Errorf("the blob is still there: %v", err)
	}
	if out := stdout.String(); !strings.Contains(out, "Estimated freed: ") || strings.Contains(out, "Estimated freed: 0 B") ||
		!strings.Contains(out, "Free space on ~") {
		t.Errorf("output:\n%s", out)
	}

	// The JSON has the free space before and after; a dry run has none.
	for _, apply := range []bool{false, true} {
		args := []string{"clean", "--global", "--json"}
		if apply {
			args = append(args, "--apply")
		}
		stdout.Reset()
		if code := run(args, &stdout, &stderr); code != 0 {
			t.Fatalf("exit %d: %s", code, stderr.String())
		}
		var got struct {
			HomeVolume *struct {
				FreeBefore int64  `json:"free_before"`
				FreeAfter  int64  `json:"free_after"`
				Error      string `json:"error"`
			} `json:"home_volume"`
		}
		if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
			t.Fatalf("%v\n%s", err, stdout.String())
		}
		if apply != (got.HomeVolume != nil) {
			t.Errorf("apply %v: home_volume = %+v", apply, got.HomeVolume)
		} else if apply && got.HomeVolume.Error == "" && got.HomeVolume.FreeBefore <= 0 {
			t.Errorf("home_volume = %+v", got.HomeVolume)
		}
	}
}

func TestCleanGlobalExitsNonZeroOnFailure(t *testing.T) {
	setup(t)
	fakeTool(t, "uv", `[ "$*" = "cache dir" ] && { echo /no/such/cache; exit 0; }; echo "cannot prune" >&2; exit 4`)
	var stdout, stderr bytes.Buffer
	code := run([]string{"clean", "--global", "--apply"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stdout.String(), "cannot prune") || !strings.Contains(stdout.String(), "Failed: 1") {
		t.Errorf("exit %d:\n%s", code, stdout.String())
	}
}

func TestDisk(t *testing.T) {
	setup(t)
	tests := []struct {
		name string
		args []string
		code int
		out  string
		errs string
	}{
		{"plain", []string{"disk"}, 0, "Free space on ~: ", ""},
		{"below the size", []string{"disk", "--warn-below", "1000000TiB"}, 0, "Warning: only", ""},
		{"above the size", []string{"disk", "--warn-below", "0"}, 0, "", ""},
		{"bad size still exits 0", []string{"disk", "--warn-below", "lots"}, 0, "", "invalid size"},
	}
	for _, tt := range tests {
		var stdout, stderr bytes.Buffer
		code := run(tt.args, &stdout, &stderr)
		if code != tt.code || !strings.Contains(stdout.String(), tt.out) || !strings.Contains(stderr.String(), tt.errs) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", tt.name, code, stdout.String(), stderr.String())
		}
		if tt.out == "" && stdout.Len() != 0 {
			t.Errorf("%s: stdout %q, want none", tt.name, stdout.String())
		}
	}
}

func TestDiskWarnBelowExitsZeroWhenHomeIsMissing(t *testing.T) {
	setup(t)
	t.Setenv("HOME", filepath.Join(t.TempDir(), "gone"))
	var stdout, stderr bytes.Buffer
	if code := run([]string{"disk", "--warn-below", "1GiB"}, &stdout, &stderr); code != 0 {
		t.Errorf("exit %d, want 0", code)
	}
	if code := run([]string{"disk"}, &stdout, &stderr); code != 1 {
		t.Errorf("without --warn-below, exit %d, want 1", code)
	}
}

func TestEmptySelectionArguments(t *testing.T) {
	home := setup(t)
	t.Chdir(home)
	// Invalid arguments must fail before Plonge loads the rules or scans.
	mkfile(t, filepath.Join(home, "config", "plonge", "rules.toml"), "[")
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"scan", "--no-mise", "--root="}, "empty root"},
		{[]string{"clean", "--no-mise", "--root", ""}, "empty root"},
		{[]string{"clean", "--no-mise", "--root", ".", "--min-size="}, "invalid size"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(tt.args, &stdout, &stderr); code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), tt.want) {
			t.Errorf("run(%q) = %d, stdout %q, stderr %q", tt.args, code, stdout.String(), stderr.String())
		}
	}
}

func TestUsage(t *testing.T) {
	tests := []struct {
		args []string
		code int
		out  string
	}{
		{[]string{"--help"}, 0, "Usage: plonge"},
		{[]string{"scan", "--help"}, 0, "--no-mise"},
		{nil, 2, ""},
		{[]string{"nope"}, 2, ""},
		{[]string{"clean", "--help"}, 0, "--include-active"},
		{[]string{"clean", "--no-mise"}, 2, ""},
		{[]string{"clean", "--min-size", "lots"}, 2, ""},
		{[]string{"clean", "--global", "--include-active"}, 2, ""},
		{[]string{"clean", "--global", "--min-size", "1G"}, 2, ""},
		{[]string{"clean", "--global", "--root", "x"}, 2, ""},
		{[]string{"clean", "--include-clear"}, 2, ""},
		{[]string{"scan", "--no-mise"}, 2, ""},
		{[]string{"scan", "extra"}, 2, ""},
		{[]string{"disk", "--help"}, 0, "--warn-below"},
		{[]string{"disk", "extra"}, 2, ""},
		{[]string{"protect", "--help"}, 0, "--note"},
		{[]string{"unprotect", "--help"}, 0, "Usage: plonge unprotect"},
		{[]string{"protect", "a", "b"}, 2, ""},
		{[]string{"unprotect", "--note", "x"}, 2, ""},
		{[]string{"mcp", "--help"}, 0, "stdio"},
		{[]string{"mcp", "extra"}, 2, ""},
	}
	for _, tt := range tests {
		var stdout, stderr bytes.Buffer
		code := run(tt.args, &stdout, &stderr)
		if code != tt.code || !strings.Contains(stdout.String(), tt.out) {
			t.Errorf("run(%q) = %d, stdout %q", tt.args, code, stdout.String())
		}
	}
}

// folderOfRepos makes a folder that is not a Git work tree
// and holds two Git repositories, each with a mise record and a node_modules.
// It returns the folder and the two repositories.
func folderOfRepos(t *testing.T, home string) (folder string, repos []string) {
	t.Helper()
	folder = filepath.Join(home, "code")
	tracked := filepath.Join(home, "state", "mise", "tracked-configs")
	if err := os.MkdirAll(tracked, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one", "two"} {
		repo := filepath.Join(folder, name)
		gitInit(t, repo)
		mkfile(t, filepath.Join(repo, "mise.toml"), "")
		mkfile(t, filepath.Join(repo, ".gitignore"), "node_modules/\n")
		mkfile(t, filepath.Join(repo, "node_modules", "x.js"), "x")
		if err := os.Symlink(filepath.Join(repo, "mise.toml"), filepath.Join(tracked, name)); err != nil {
			t.Fatal(err)
		}
		repos = append(repos, repo)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", home)
	return folder, repos
}

func TestRootOutsideGitKeepsProjectsInside(t *testing.T) {
	home := setup(t)
	folder, repos := folderOfRepos(t, home)
	for _, args := range [][]string{
		{"scan", "--json", "--root", folder},
		{"clean", "--json", "--include-active", "--root", folder},
	} {
		t.Run(args[0], func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr); code != 0 {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
			var got struct {
				Caches       []struct{ Path string } `json:"caches"`
				Items        []struct{ Path string } `json:"items"`
				SkippedRoots []struct {
					Path   string `json:"path"`
					Reason string `json:"reason"`
				} `json:"skipped_roots"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
				t.Fatalf("%v\n%s", err, stdout.String())
			}
			paths := got.Caches
			if args[0] == "clean" {
				paths = got.Items
			}
			var found []string
			for _, c := range paths {
				found = append(found, c.Path)
			}
			want := []string{filepath.Join(repos[0], "node_modules"), filepath.Join(repos[1], "node_modules")}
			if strings.Join(found, "\n") != strings.Join(want, "\n") {
				t.Errorf("caches = %q, want %q\n%s", found, want, stdout.String())
			}
			if len(got.SkippedRoots) != 1 || got.SkippedRoots[0].Path != folder ||
				got.SkippedRoots[0].Reason != "not in a Git work tree" {
				t.Errorf("skipped roots = %+v, want only %s", got.SkippedRoots, folder)
			}
		})
	}
}

// TestCleanTextListsSkippedRoots checks that clean names a root it skipped,
// so that a --root outside Git does not look like a project with no caches.
func TestCleanTextListsSkippedRoots(t *testing.T) {
	home := setup(t)
	folder, _ := folderOfRepos(t, home)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"clean", "--include-active", "--root", folder}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	want := "Skipped root " + report.Tilde(folder, home) + ": not in a Git work tree\n"
	if !strings.Contains(stdout.String(), want) {
		t.Errorf("output lacks %q:\n%s", want, stdout.String())
	}
}

// TestCleanRefusesCacheThatAProcessUses starts a process that works
// in a cache, and checks that clean keeps the cache and names the process.
func TestCleanRefusesCacheThatAProcessUses(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no process inspector for " + runtime.GOOS)
	}
	home := setup(t)
	t.Setenv("GIT_CEILING_DIRECTORIES", home)
	project := filepath.Join(home, "app")
	quietRepo(t, project)
	cache := filepath.Join(project, "node_modules")
	sleep := exec.Command("/bin/sleep", "60")
	sleep.Dir = cache
	if err := sleep.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sleep.Process.Kill(); _ = sleep.Wait() })

	var stdout, stderr bytes.Buffer
	args := []string{"clean", "--no-mise", "--root", project, "--apply"}
	if code := run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	want := fmt.Sprintf("Refused ~/app/node_modules: in use by sleep (PID %d), which works in it\n", sleep.Process.Pid)
	if out := stdout.String(); !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
	if _, err := os.Stat(cache); err != nil {
		t.Errorf("a cache that a process uses was deleted: %v", err)
	}
}

func TestProtectKeepsCaches(t *testing.T) {
	home := setup(t)
	t.Setenv("GIT_CEILING_DIRECTORIES", home)
	project := filepath.Join(home, "srv", "bot")
	quietRepo(t, project)
	cache := filepath.Join(project, "node_modules")
	// Git gives the mark's folder with symlinks resolved, so the report
	// shows it in that form, here outside the unresolved home.
	realProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(realProject, ".git", "plonge-protect")
	shown := report.Tilde(mark, home)
	runOK := func(args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 0 {
			t.Fatalf("run(%q) = %d: %s", args, code, stderr.String())
		}
		return stdout.String()
	}

	protected := "Protected ~/srv/bot: mark at " + shown + "\n"
	if out := runOK("protect", project, "--note", "bot.service"); out != protected {
		t.Errorf("protect output %q, want %q", out, protected)
	}
	t.Chdir(filepath.Join(project, "node_modules"))
	if out := runOK("protect"); out != protected {
		t.Errorf("second protect output %q, want %q", out, protected)
	}
	if body, err := os.ReadFile(mark); err != nil || string(body) != "bot.service\n" {
		t.Errorf("mark %q, %v; protect without --note must keep the note", body, err)
	}
	// A new note replaces the mark with a new file; it does not rewrite the old one.
	before, err := os.Lstat(mark)
	if err != nil {
		t.Fatal(err)
	}
	runOK("protect", "--note", "bot.service", project)
	if after, err := os.Lstat(mark); err != nil || os.SameFile(before, after) {
		t.Errorf("protect --note rewrote the mark in place: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(mark)); len(entries) == 0 {
		t.Fatal("no Git directory")
	} else {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".plonge-protect") {
				t.Errorf("protect left %s", e.Name())
			}
		}
	}

	args := []string{"--no-mise", "--root", project}
	line := "Protected ~/srv/bot: 1 cache kept (bot.service); mark at " + shown + "\n"
	out := runOK(append([]string{"scan"}, args...)...)
	if !strings.Contains(out, line) || !strings.Contains(out, "Total: 0 B in 0 caches") ||
		strings.Contains(out, "Refused") || strings.Contains(out, report.UnprotectHint) {
		t.Errorf("scan output:\n%s", out)
	}
	out = runOK(append([]string{"clean", "--apply", "--include-active"}, args...)...)
	if !strings.Contains(out, line+report.UnprotectHint+"\n") || strings.Contains(out, "Refused") {
		t.Errorf("clean output:\n%s", out)
	}
	if _, err := os.Stat(cache); err != nil {
		t.Fatalf("clean deleted a protected cache: %v", err)
	}

	var got struct {
		Items     []struct{ Path string }
		Refused   []struct{ Path string }
		Selected  struct{ Caches int }
		Protected []map[string]any
	}
	out = runOK(append([]string{"clean", "--json"}, args...)...)
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := []map[string]any{{
		"project": project, "repository": project, "mark": mark, "note": "bot.service", "caches": float64(1),
	}}
	if len(got.Items) != 0 || len(got.Refused) != 0 || got.Selected.Caches != 0 || !reflect.DeepEqual(got.Protected, want) {
		t.Errorf("clean JSON:\n%s", out)
	}

	removed := "Removed the mark at " + shown + "\nNo protect pattern matches ~/srv/bot\n"
	if out := runOK("unprotect", project); out != removed {
		t.Errorf("unprotect output %q, want %q", out, removed)
	}
	if out := runOK("unprotect", project); out != "No mark at "+shown+"\nNo protect pattern matches ~/srv/bot\n" {
		t.Errorf("second unprotect output %q", out)
	}

	// A pattern in the rules file protects the checkout without a mark.
	pattern := filepath.Join(home, "srv", "*")
	mkfile(t, filepath.Join(home, "config", "plonge", "rules.toml"), "protect = ["+strconv.Quote(pattern)+"]\n")
	if out := runOK("unprotect", project); out != "No mark at "+shown+"\nStill protected ~/srv/bot: protect lists "+pattern+"\n" {
		t.Errorf("unprotect with a pattern: output %q", out)
	}
	out = runOK(append([]string{"clean"}, args...)...)
	if want := "Protected ~/srv/bot: 1 cache kept; protect lists " + filepath.Join(home, "srv", "*") + "\n"; !strings.Contains(out, want) ||
		strings.Contains(out, report.UnprotectHint) {
		t.Errorf("clean output lacks %q, or has the hint:\n%s", want, out)
	}
	out = runOK(append([]string{"scan", "--json"}, args...)...)
	if !strings.Contains(out, `"pattern": `+strconv.Quote(filepath.Join(home, "srv", "*"))) {
		t.Errorf("scan JSON lacks the pattern:\n%s", out)
	}
}

// TestProtectNeedsWorkTree runs the commands in a bare repository.
// Git stops there and does not look further up for a work tree,
// which plonge would otherwise find even above GIT_CEILING_DIRECTORIES.
func TestProtectNeedsWorkTree(t *testing.T) {
	home := setup(t)
	bare := filepath.Join(home, "bare.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v\n%s", err, out)
	}
	for _, cmd := range []string{"protect", "unprotect"} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{cmd, bare}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "is not in a Git work tree") {
			t.Errorf("%s in a bare repository = %d, stderr %q", cmd, code, stderr.String())
		}
	}
	if _, err := os.Lstat(filepath.Join(bare, "plonge-protect")); !os.IsNotExist(err) {
		t.Errorf("protect wrote a mark in a bare repository: %v", err)
	}
}

func TestProtectNoteLimits(t *testing.T) {
	home := setup(t)
	project := filepath.Join(home, "app")
	gitInit(t, project)
	mark := filepath.Join(project, ".git", "plonge-protect")
	for _, note := range []string{"a\nb", "a\tb", "\xff", strings.Repeat("é", 201)} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{"protect", project, "--note", note}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "--note must") {
			t.Errorf("protect --note %q = %d, stderr %q", note, code, stderr.String())
		}
	}
	if _, err := os.Lstat(mark); !os.IsNotExist(err) {
		t.Errorf("a rejected note made a mark: %v", err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"protect", project, "--note", strings.Repeat("é", 200)}, &stdout, &stderr); code != 0 {
		t.Errorf("protect with a note of 200 characters = %d: %s", code, stderr.String())
	}
}

// TestProtectKeepsMarkMode replaces a mark with a new note
// and keeps the mode that the mark had.
func TestProtectKeepsMarkMode(t *testing.T) {
	home := setup(t)
	project := filepath.Join(home, "app")
	gitInit(t, project)
	mark := filepath.Join(project, ".git", "plonge-protect")
	mkfile(t, mark, "old\n")
	if err := os.Chmod(mark, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"protect", project, "--note", "new"}, &stdout, &stderr); code != 0 {
		t.Fatalf("protect = %d: %s", code, stderr.String())
	}
	info, err := os.Lstat(mark)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v; want 0600", info.Mode(), err)
	}
	if body, _ := os.ReadFile(mark); string(body) != "new\n" {
		t.Errorf("mark %q", body)
	}
}

// TestUnprotectFollowsSymlinkBeforeDotDot removes the mark of the checkout
// that the file system reaches through link/.., not of the checkout
// that holds the link, which cleaning the path as text would name.
func TestUnprotectFollowsSymlinkBeforeDotDot(t *testing.T) {
	home := setup(t)
	a, b := filepath.Join(home, "a"), filepath.Join(home, "b")
	gitInit(t, a)
	gitInit(t, b)
	if err := os.Mkdir(filepath.Join(a, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(a, "sub"), filepath.Join(b, "link")); err != nil {
		t.Fatal(err)
	}
	markA, markB := filepath.Join(a, ".git", "plonge-protect"), filepath.Join(b, ".git", "plonge-protect")
	mkfile(t, markA, "")
	mkfile(t, markB, "")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"unprotect", b + "/link/.."}, &stdout, &stderr); code != 0 {
		t.Fatalf("unprotect = %d: %s", code, stderr.String())
	}
	if _, err := os.Lstat(markA); !os.IsNotExist(err) {
		t.Errorf("the mark of a is still there: %v", err)
	}
	if _, err := os.Lstat(markB); err != nil {
		t.Errorf("unprotect removed the mark of b: %v", err)
	}
}

// TestCleanKeepsCacheProtectedThroughAlias scans one checkout through
// two paths, where only the path through a symlink matches a protect
// pattern, and keeps its cache in both roots, also with --apply.
func TestCleanKeepsCacheProtectedThroughAlias(t *testing.T) {
	home := setup(t)
	t.Setenv("GIT_CEILING_DIRECTORIES", home)
	srv := filepath.Join(home, "srv")
	project := filepath.Join(srv, "app")
	quietRepo(t, project)
	alias := filepath.Join(home, "alias")
	if err := os.Symlink(srv, alias); err != nil {
		t.Fatal(err)
	}
	viaAlias := filepath.Join(alias, "app")
	mkfile(t, filepath.Join(home, "config", "plonge", "rules.toml"), "protect = ["+strconv.Quote(viaAlias)+"]\n")

	args := []string{"clean", "--apply", "--include-active", "--no-mise", "--root", project, "--root", viaAlias}
	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	// One line for the checkout, under the path of whichever root comes first.
	want := ": 1 cache kept; protect lists " + viaAlias + "\n"
	if out := stdout.String(); strings.Count(out, "Protected ~/") != 1 || !strings.Contains(out, want) ||
		strings.Contains(out, "deleted") || strings.Contains(out, report.UnprotectHint) {
		t.Errorf("output lacks %q, or deleted something, or has the hint:\n%s", want, out)
	}
	if _, err := os.Stat(filepath.Join(project, "node_modules", "x.js")); err != nil {
		t.Errorf("clean deleted the protected cache: %v", err)
	}
}

// TestUnprotectSaysWhenItCannotTell removes the mark and fails, without
// promising protection, when it cannot read the protect patterns.
func TestUnprotectSaysWhenItCannotTell(t *testing.T) {
	home := setup(t)
	project := filepath.Join(home, "app")
	gitInit(t, project)
	mark := filepath.Join(project, ".git", "plonge-protect")
	mkfile(t, mark, "")
	mkfile(t, filepath.Join(home, "config", "plonge", "rules.toml"), "protect = [\"relative/x\"]\n")
	var stdout, stderr bytes.Buffer
	code := run([]string{"unprotect", project}, &stdout, &stderr)
	if code != 1 || !strings.HasPrefix(stdout.String(), "Removed the mark at ") ||
		!strings.Contains(stderr.String(), "cannot tell whether a protect pattern still protects ~/app") ||
		strings.Contains(stdout.String()+stderr.String(), "stays protected") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	if _, err := os.Lstat(mark); !os.IsNotExist(err) {
		t.Errorf("the mark is still there: %v", err)
	}
}

// aliasSetup makes ~/srv and a symlink ~/alias to it,
// and writes a rules file that protects pattern.
func aliasSetup(t *testing.T, home, pattern string) (srv, alias string) {
	t.Helper()
	t.Setenv("GIT_CEILING_DIRECTORIES", home)
	srv, alias = filepath.Join(home, "srv"), filepath.Join(home, "alias")
	if err := os.MkdirAll(srv, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(srv, alias); err != nil {
		t.Fatal(err)
	}
	if pattern != "" {
		mkfile(t, filepath.Join(home, "config", "plonge", "rules.toml"), "protect = ["+strconv.Quote(pattern)+"]\n")
	}
	return srv, alias
}

func cleanApply(t *testing.T, roots ...string) string {
	t.Helper()
	args := []string{"clean", "--apply", "--include-active", "--no-mise"}
	for _, r := range roots {
		args = append(args, "--root", r)
	}
	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, stderr.String(), stdout.String())
	}
	return stdout.String()
}

// TestCleanKeepsNestedCheckoutProtectedThroughAlias protects a checkout
// nested in a root by a pattern that names it only through a symlink.
func TestCleanKeepsNestedCheckoutProtectedThroughAlias(t *testing.T) {
	home := setup(t)
	pattern := filepath.Join(home, "alias", "app", "vendor", "lib")
	srv, alias := aliasSetup(t, home, pattern)
	app := filepath.Join(srv, "app")
	quietRepo(t, app)
	lib := filepath.Join(app, "vendor", "lib")
	quietRepo(t, lib)
	out := cleanApply(t, app, filepath.Join(alias, "app"))
	want := "Protected ~/srv/app/vendor/lib (as ~/alias/app/vendor/lib): 1 cache kept; protect lists " + pattern + "\n"
	if !strings.Contains(out, want) || !strings.Contains(out, "Resolved root ~/alias/app to ~/srv/app\n") {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
	if _, err := os.Stat(filepath.Join(lib, "node_modules", "x.js")); err != nil {
		t.Errorf("clean deleted the protected cache: %v", err)
	}
	if _, err := os.Stat(filepath.Join(app, "node_modules")); !os.IsNotExist(err) {
		t.Errorf("clean kept the unprotected cache of the outer checkout: %v", err)
	}
}

// TestCleanKeepsCacheProtectedThroughRootWithoutCaches protects a
// checkout by a pattern for the path of a root that has no caches,
// given through a symlink, while another root holds the cache.
func TestCleanKeepsCacheProtectedThroughRootWithoutCaches(t *testing.T) {
	home := setup(t)
	pattern := filepath.Join(home, "alias", "app")
	srv, alias := aliasSetup(t, home, pattern)
	app := filepath.Join(srv, "app")
	quietRepo(t, app)
	api := filepath.Join(app, "api")
	mkfile(t, filepath.Join(api, "node_modules", "x.js"), "x")
	if err := os.Remove(filepath.Join(app, "node_modules", "x.js")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(app, "node_modules")); err != nil {
		t.Fatal(err)
	}
	mkfile(t, filepath.Join(app, "docs", "index.md"), "")
	out := cleanApply(t, api, filepath.Join(alias, "app", "docs"))
	if want := "Protected ~/srv/app (as ~/alias/app): 1 cache kept; protect lists " + pattern + "\n"; !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
	if _, err := os.Stat(filepath.Join(api, "node_modules", "x.js")); err != nil {
		t.Errorf("clean deleted the protected cache: %v", err)
	}
}

// TestCleanKeepsSwiftPMCacheWithDependencyProtectedThroughAlias refuses
// a .build whose dependency checkout a pattern names only through a symlink.
func TestCleanKeepsSwiftPMCacheWithDependencyProtectedThroughAlias(t *testing.T) {
	home := setup(t)
	pattern := filepath.Join(home, "alias", "app", ".build", "checkouts", "dep")
	srv, alias := aliasSetup(t, home, pattern)
	app := filepath.Join(srv, "app")
	gitInit(t, app)
	mkfile(t, filepath.Join(app, ".gitignore"), ".build/\n")
	mkfile(t, filepath.Join(app, "Package.swift"), "// swift-tools-version:5.9\n")
	dep := filepath.Join(app, ".build", "checkouts", "dep")
	gitInit(t, dep)
	out := cleanApply(t, app, filepath.Join(alias, "app"))
	want := "Refused ~/srv/app/.build: contains a Git repository at checkouts/dep that is protected: protect lists " + pattern + "\n"
	if !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
	if _, err := os.Stat(filepath.Join(dep, ".git")); err != nil {
		t.Errorf("clean deleted the dependency: %v", err)
	}
}

// TestScanDeduplicatesAliasRoots scans a folder given by its own path
// and through a symlink once, and says which path the symlink gave.
func TestScanDeduplicatesAliasRoots(t *testing.T) {
	home := setup(t)
	srv, alias := aliasSetup(t, home, "")
	quietRepo(t, srv)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"scan", "--json", "--no-mise", "--root", srv, "--root", alias}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var got struct {
		Roots     int
		Caches    []struct{ Path string }
		Spellings []struct{ Path, As string }
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("%v\n%s", err, stdout.String())
	}
	if got.Roots != 1 || len(got.Caches) != 1 || len(got.Spellings) != 1 || got.Spellings[0].Path != srv || got.Spellings[0].As != alias {
		t.Errorf("result %+v", got)
	}
	stdout.Reset()
	if code := run([]string{"scan", "--no-mise", "--root", srv, "--root", alias}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if out := stdout.String(); !strings.Contains(out, "Roots: 1 scanned, 0 skipped\nResolved root ~/alias to ~/srv\n") {
		t.Errorf("output:\n%s", out)
	}
}

// TestUnprotectSaysWhenGitFails removes the mark and fails, without
// promising protection, when Git fails during the pattern check.
func TestUnprotectSaysWhenGitFails(t *testing.T) {
	home := setup(t)
	project := filepath.Join(home, "app")
	gitInit(t, project)
	mark := filepath.Join(project, ".git", "plonge-protect")
	mkfile(t, mark, "")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	// This git works while the mark exists, and fails once unprotect removes it.
	fake := t.TempDir()
	mkfile(t, filepath.Join(fake, "git"), "#!/bin/sh\nif [ ! -e \"$PLONGE_TEST_MARK\" ]; then echo 'fatal: test failure' >&2; exit 128; fi\nexec \""+realGit+"\" \"$@\"\n")
	if err := os.Chmod(filepath.Join(fake, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PLONGE_TEST_MARK", mark)
	var stdout, stderr bytes.Buffer
	code := run([]string{"unprotect", project}, &stdout, &stderr)
	if code != 1 || !strings.HasPrefix(stdout.String(), "Removed the mark at ") ||
		!strings.Contains(stderr.String(), "cannot tell whether a protect pattern still protects ~/app") ||
		!strings.Contains(stderr.String(), "test failure") || strings.Contains(stdout.String(), "No protect pattern") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}

// TestUnprotectReportsNegation says that a negation excludes the checkout,
// after it removes the mark.
func TestUnprotectReportsNegation(t *testing.T) {
	home := setup(t)
	project := filepath.Join(home, "srv", "app")
	gitInit(t, project)
	mark := filepath.Join(project, ".git", "plonge-protect")
	mkfile(t, mark, "")
	mkfile(t, filepath.Join(home, "config", "plonge", "rules.toml"),
		"protect = ["+strconv.Quote(filepath.Join(home, "srv", "*"))+", "+strconv.Quote("!"+project)+"]\n")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"unprotect", project}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	want := "Removed the mark at ~/srv/app/.git/plonge-protect\nNot protected by a pattern at ~/srv/app: protect lists !" + project + ", which excludes it\n"
	if stdout.String() != want {
		t.Errorf("output %q, want %q", stdout.String(), want)
	}
}

// TestScanListsSpellingsOfSkippedRoots reports how a root given through
// a symlink resolved, apart from whether plonge scanned it,
// and keeps the pair in the JSON output.
func TestScanListsSpellingsOfSkippedRoots(t *testing.T) {
	home := setup(t)
	_, alias := aliasSetup(t, home, "")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"scan", "--no-mise", "--root", alias}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if out := stdout.String(); strings.Contains(out, "Scanned ") || !strings.Contains(out, "Resolved root ~/alias to ~/srv\n") ||
		!strings.Contains(out, "Skipped root ~/srv: not in a Git work tree") {
		t.Errorf("output:\n%s", out)
	}
	stdout.Reset()
	if code := run([]string{"scan", "--json", "--no-mise", "--root", alias}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var got struct {
		Spellings []struct {
			Path, As string
			Root     bool
		}
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Spellings) != 1 || got.Spellings[0].As != alias || !got.Spellings[0].Root {
		t.Errorf("spellings %+v", got.Spellings)
	}
}

// TestCleanKeepsCacheProtectedThroughRenamedChild protects a checkout by a
// pattern for its path through a root given as alias/app/manual, where
// manual is a symlink to docs.
func TestCleanKeepsCacheProtectedThroughRenamedChild(t *testing.T) {
	home := setup(t)
	pattern := filepath.Join(home, "alias", "app")
	srv, alias := aliasSetup(t, home, pattern)
	app := filepath.Join(srv, "app")
	quietRepo(t, app)
	mkfile(t, filepath.Join(app, "docs", "index.md"), "")
	if err := os.Symlink("docs", filepath.Join(app, "manual")); err != nil {
		t.Fatal(err)
	}
	api := filepath.Join(app, "api")
	mkfile(t, filepath.Join(api, "node_modules", "x.js"), "x")
	out := cleanApply(t, api, filepath.Join(alias, "app", "manual"))
	if want := "Protected ~/srv/app (as ~/alias/app): 1 cache kept; protect lists " + pattern + "\n"; !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
	if _, err := os.Stat(filepath.Join(api, "node_modules", "x.js")); err != nil {
		t.Errorf("clean deleted the protected cache: %v", err)
	}
}
