package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattt/plonge/internal/scan"
)

// fakePaseo puts a fake paseo alone on PATH that writes a JSON list.
func fakePaseo(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	body := "#!/bin/sh\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(dir, "paseo"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// noPaseo leaves PATH empty of tools.
func noPaseo(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
}

func mkdir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func source(t *testing.T, sources []scan.Source, name string) scan.Source {
	t.Helper()
	for _, s := range sources {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no source %q in %+v", name, sources)
	return scan.Source{}
}

func TestPaseoBusy(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	running := mkdir(t, filepath.Join(home, "running"))
	starting := mkdir(t, filepath.Join(home, "starting"))
	idle := mkdir(t, filepath.Join(home, "idle"))
	other := mkdir(t, filepath.Join(home, "running-other"))
	mkdir(t, filepath.Join(running, "pkg"))
	// The link makes the agent's directory differ from the root's spelling.
	if err := os.Symlink(starting, filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	// Paseo writes paths inside the home directory with a leading ~/.
	// An idle agent's directory is not used, so it need not be absolute.
	fakePaseo(t, `[ "$*" = "ls --json --global --background" ] || exit 9
/bin/cat <<'EOF'
[{"cwd":"~/running/pkg","status":"running"},
 {"cwd":"~/link","status":"initializing"},
 {"cwd":"~/idle","status":"idle"},
 {"cwd":"","status":"idle"},
 {"cwd":"~/idle","status":"error"},
 {"cwd":"~/idle","status":"closed"},
 {"status":"closed"},
 {"cwd":null,"status":"idle","extra":{"a":[1]}}]
EOF`)
	now := time.Now()
	old := now.Add(-72 * time.Hour)
	roots := []scan.Root{
		{Path: running, LastActivity: old, ActivitySource: "git"},
		{Path: starting, LastActivity: old, ActivitySource: "git"},
		{Path: idle, LastActivity: old, ActivitySource: "git"},
		{Path: other, LastActivity: old, ActivitySource: "git"},
	}
	sources := Apply(context.Background(), roots, home, now)
	for i, want := range []bool{true, true, false, false} {
		if roots[i].Busy != want {
			t.Errorf("%s busy = %v", filepath.Base(roots[i].Path), roots[i].Busy)
		}
		if want && (!roots[i].LastActivity.Equal(now) || roots[i].ActivitySource != SourcePaseo) {
			t.Errorf("%s: %+v", filepath.Base(roots[i].Path), roots[i])
		}
		if !want && roots[i].ActivitySource != "git" {
			t.Errorf("%s: %+v", filepath.Base(roots[i].Path), roots[i])
		}
	}
	if s := source(t, sources, SourcePaseo); s.Status != scan.SourceUsed {
		t.Errorf("paseo source = %+v", s)
	}
	if Busy(context.Background(), running, home) == "" || Busy(context.Background(), idle, home) != "" {
		t.Error("Busy disagrees with Apply")
	}
}

func TestPaseoMissing(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	noPaseo(t)
	root := t.TempDir()
	roots := []scan.Root{{Path: root}}
	s := source(t, Apply(context.Background(), roots, t.TempDir(), time.Now()), SourcePaseo)
	if s.Status != scan.SourceSkipped || !strings.Contains(s.Reason, "not on PATH") {
		t.Errorf("source = %+v", s)
	}
	if roots[0].Busy || Busy(context.Background(), root, t.TempDir()) != "" {
		t.Error("a root is busy without paseo on PATH")
	}
}

// TestPaseoFailed checks that every root is busy
// when paseo is on PATH but its status cannot be read.
func TestPaseoFailed(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	tests := []struct {
		name   string
		script string
		reason string
	}{
		{"fails", `echo "no daemon" >&2; exit 1`, "no daemon"},
		{"bad output", `echo not json`, "cannot read"},
		{"null", `echo null`, "not a JSON array"},
		{"object", `echo '{"cwd":"/","status":"running"}'`, "cannot read"},
		{"empty cwd", `echo '[{"cwd":"","status":"running"}]'`, "no absolute working directory"},
		{"missing cwd", `echo '[{"status":"initializing"}]'`, "no absolute working directory"},
		{"relative cwd", `echo '[{"cwd":"code/app","status":"running"}]'`, "no absolute working directory"},
		{"other user", `echo '[{"cwd":"~other/app","status":"running"}]'`, "no absolute working directory"},
		// An entry that Plonge cannot read might be a running agent,
		// so it fails the source even when the other entries are harmless.
		{"null entry", `echo '[{"cwd":"/","status":"idle"},null]'`, "Paseo agent 2 of 2 is not a JSON object"},
		{"string entry", `echo '["running"]'`, "Paseo agent 1 of 1 is not a JSON object"},
		{"array entry", `echo '[[]]'`, "is not a JSON object"},
		{"no status", `echo '[{"cwd":"/"}]'`, "Paseo agent 1 of 1 has no status"},
		{"null status", `echo '[{"cwd":"/","status":null}]'`, "has a status that is not a string"},
		{"number status", `echo '[{"cwd":"/","status":1}]'`, "has a status that is not a string"},
		{"capital key", `echo '[{"cwd":"/","Status":"idle"}]'`, "has no status"},
		{"empty status", `echo '[{"cwd":"/","status":""}]'`, `has an unknown status ""`},
		{"unknown status", `echo '[{"cwd":"/","status":"paused"}]'`, `has an unknown status "paused"`},
		{"long status", `echo '[{"cwd":"/","status":"` + strings.Repeat("x", 100) + `"}]'`, `"` + strings.Repeat("x", 40) + `..."`},
		{"number cwd", `echo '[{"cwd":1,"status":"idle"}]'`, "has a cwd that is not a string"},
		// exec makes the timeout kill the sleep itself.
		{"times out", `exec /bin/sleep 5`, "did not finish"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakePaseo(t, tt.script)
			saved := paseoTimeout
			paseoTimeout = 200 * time.Millisecond
			t.Cleanup(func() { paseoTimeout = saved })

			old := time.Now().Add(-72 * time.Hour)
			root := t.TempDir()
			roots := []scan.Root{
				{Path: root, LastActivity: old, ActivitySource: "git"},
				{Path: t.TempDir(), Skipped: "not in a Git work tree"},
			}
			s := source(t, Apply(context.Background(), roots, home, time.Now()), SourcePaseo)
			if s.Status != scan.SourceFailed || !strings.Contains(s.Reason, tt.reason) {
				t.Errorf("source = %+v", s)
			}
			if !roots[0].Busy || !roots[0].LastActivity.Equal(old) || roots[0].ActivitySource != "git" {
				t.Errorf("root = %+v", roots[0])
			}
			if roots[1].Busy {
				t.Error("a skipped root is busy")
			}
			if got := Busy(context.Background(), root, home); !strings.Contains(got, "Paseo status unknown") || !strings.Contains(got, tt.reason) {
				t.Errorf("Busy = %q", got)
			}
		})
	}
}

func TestExpandHome(t *testing.T) {
	tests := []struct{ path, home, want string }{
		{"~", "/h", "/h"},
		{"~/", "/h", "/h"},
		{"~/code/app", "/h", "/h/code/app"},
		{"~other/app", "/h", "~other/app"},
		{"/abs/~/x", "/h", "/abs/~/x"},
		{"~/code", "", "~/code"},
	}
	for _, tt := range tests {
		if got := expandHome(tt.path, tt.home); got != tt.want {
			t.Errorf("expandHome(%q, %q) = %q, want %q", tt.path, tt.home, got, tt.want)
		}
	}
}

// TestPaseoBareHome checks that an agent whose cwd is ~ makes the home root busy.
func TestPaseoBareHome(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	fakePaseo(t, `echo '[{"cwd":"~","status":"running"}]'`)
	roots := []scan.Root{{Path: home}, {Path: t.TempDir()}}
	Apply(context.Background(), roots, home, time.Now())
	if !roots[0].Busy || roots[1].Busy {
		t.Errorf("roots = %+v", roots)
	}
}

func TestEncodeFolder(t *testing.T) {
	tests := map[string]string{
		"/Users/me/Code/app":          "-Users-me-Code-app",
		"/Users/me/.paseo/worktrees":  "-Users-me--paseo-worktrees",
		"/Users/me/my_app, v2?/a b.c": "-Users-me-my-app--v2--a-b-c",
	}
	for in, want := range tests {
		if got := encodeFolder(in); got != want {
			t.Errorf("encodeFolder(%q) = %q, want %q", in, got, want)
		}
	}
}

func transcript(t *testing.T, projects, cwd, name string, at time.Time) {
	t.Helper()
	path := filepath.Join(projects, encodeFolder(cwd), name)
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeActivity(t *testing.T) {
	noPaseo(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	projects := filepath.Join(home, ".claude", "projects")
	now := time.Now().Truncate(time.Second)
	old := now.Add(-72 * time.Hour)
	recent := now.Add(-time.Hour)
	older := now.Add(-100 * time.Hour)

	newer := filepath.Join(home, "code", "newer")
	stale := filepath.Join(home, "code", "stale")
	none := filepath.Join(home, "code", "none")
	below := filepath.Join(home, "code", "below")
	transcript(t, projects, newer, "a.jsonl", older)
	transcript(t, projects, newer, "b.jsonl", recent)
	transcript(t, projects, newer, "ignored.txt", now)
	transcript(t, projects, stale, "a.jsonl", older)
	transcript(t, projects, filepath.Join(below, "pkg"), "a.jsonl", recent)

	roots := []scan.Root{
		{Path: newer, LastActivity: old, ActivitySource: "git"},
		{Path: stale, LastActivity: old, ActivitySource: "git"},
		{Path: none, LastActivity: old, ActivitySource: "git"},
		{Path: below, LastActivity: old, ActivitySource: "git"},
		{Path: filepath.Join(home, "skipped"), Skipped: "not a directory"},
	}
	sources := Apply(context.Background(), roots, home, now)
	if s := source(t, sources, SourceClaude); s.Status != scan.SourceUsed {
		t.Errorf("claude source = %+v", s)
	}
	if s := source(t, sources, SourcePaseo); s.Status != scan.SourceSkipped {
		t.Errorf("paseo source = %+v", s)
	}
	checks := []struct {
		at     time.Time
		source string
	}{{recent, SourceClaude}, {old, "git"}, {old, "git"}, {recent, SourceClaude}}
	for i, c := range checks {
		if !roots[i].LastActivity.Equal(c.at) || roots[i].ActivitySource != c.source {
			t.Errorf("%s: %v from %q, want %v from %q", filepath.Base(roots[i].Path),
				roots[i].LastActivity, roots[i].ActivitySource, c.at, c.source)
		}
	}
}

func TestClaudeConfigDirAndMissing(t *testing.T) {
	noPaseo(t)
	home := t.TempDir()
	config := t.TempDir()
	root := filepath.Join(home, "app")
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	transcript(t, filepath.Join(config, "projects"), root, "a.jsonl", at)

	t.Setenv("CLAUDE_CONFIG_DIR", config)
	roots := []scan.Root{{Path: root}}
	Apply(context.Background(), roots, home, time.Now())
	if !roots[0].LastActivity.Equal(at) || roots[0].ActivitySource != SourceClaude {
		t.Errorf("root = %+v", roots[0])
	}

	t.Setenv("CLAUDE_CONFIG_DIR", "")
	s := source(t, Apply(context.Background(), []scan.Root{{Path: root}}, home, time.Now()), SourceClaude)
	if s.Status != scan.SourceSkipped {
		t.Errorf("source = %+v", s)
	}
}

// TestClaudeActivityThroughSpelling finds the transcripts of an agent that
// worked in a root through the path that the user gave, such as a symlink,
// when the scan works on the physical path.
func TestClaudeActivityThroughSpelling(t *testing.T) {
	noPaseo(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	projects := filepath.Join(home, ".claude", "projects")
	now := time.Now().Truncate(time.Second)
	old := now.Add(-72 * time.Hour)
	recent := now.Add(-time.Hour)
	physical := filepath.Join(home, "srv", "app")
	given := filepath.Join(home, "alias", "app")
	transcript(t, projects, filepath.Join(given, "web"), "a.jsonl", recent)

	roots := []scan.Root{{
		Path: physical, LastActivity: old, ActivitySource: "git",
		Spellings: []scan.Spelling{{Path: physical, As: given}},
	}}
	Apply(context.Background(), roots, home, now)
	if !roots[0].LastActivity.Equal(recent) || roots[0].ActivitySource != SourceClaude {
		t.Errorf("activity %v from %q, want %v from claude", roots[0].LastActivity, roots[0].ActivitySource, recent)
	}
}
