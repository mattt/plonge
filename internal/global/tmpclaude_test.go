//go:build darwin || linux

package global

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/mattt/plonge/internal/procs"
	"github.com/mattt/plonge/internal/scan"
)

const (
	sessionA = "0d7901aa-1111-4222-8333-444455556666"
	sessionB = "7c06126f-00ac-4a2b-a19d-0c008926e2fb"
)

// claudeSetup makes a fake temporary directory with a claude-<uid> folder
// and one project folder in it, and returns the path of the project folder.
func claudeSetup(t *testing.T) (r Runner, tmp, project string, insp *fakeProcs) {
	t.Helper()
	r, tmp, insp = tmpSetup(t)
	real, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatal(err)
	}
	project = filepath.Join(real, claudeName(), "-Users-me-Code-app")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	return r, real, project, insp
}

// staleNames returns the paths of the entry's selected entries in tmp.
func staleNames(t *testing.T, e Entry, tmp string) []string {
	t.Helper()
	var names []string
	for _, p := range e.stale {
		rel, err := filepath.Rel(tmp, p)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, filepath.ToSlash(rel))
	}
	return names
}

// refusedRels returns the entry's refusals by path in tmp.
func refusedRels(t *testing.T, e Entry, tmp string) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, f := range e.RefusedFolders {
		rel, err := filepath.Rel(tmp, f.Path)
		if err != nil {
			t.Fatal(err)
		}
		got[filepath.ToSlash(rel)] = f.Reason
	}
	return got
}

// checkKept fails the test unless each path in kept exists, by a
// successful Lstat, when its value is true, and is gone when it is false.
func checkKept(t *testing.T, root string, kept map[string]bool) {
	t.Helper()
	for rel, want := range kept {
		_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
		switch {
		case want && err != nil:
			t.Errorf("%s: want it kept: %v", rel, err)
		case !want && !errors.Is(err, os.ErrNotExist):
			t.Errorf("%s: want it gone, but Lstat returned %v", rel, err)
		}
	}
}

func TestTmpDirDeletesAStaleClaudeSession(t *testing.T) {
	r, tmp, project, _ := claudeSetup(t)
	claude := filepath.Join(tmp, claudeName())
	mkfile(t, filepath.Join(project, sessionA, "scratchpad", "notes.md"), "x")
	mkfile(t, filepath.Join(project, sessionA, "tasks", "out.log"), "x")
	// Entries that do not have the shape <project>/<session> stay,
	// however old they are.
	mkfile(t, filepath.Join(project, "not-a-session", "file"), "x")
	mkfile(t, filepath.Join(project, strings.ToUpper(sessionB), "file"), "x")
	mkfile(t, filepath.Join(project, sessionB+".json"), "x")
	mkfile(t, filepath.Join(claude, "bundled-skills", "skill.md"), "x")
	mkfile(t, filepath.Join(claude, "cache-state.json"), "x")
	mkfile(t, filepath.Join(tmp, "old-file"), "x")
	ctx := context.Background()

	listed := r.List(ctx, nil)
	e := tmpEntryOf(t, r)
	rel := claudeName() + "/-Users-me-Code-app/"
	if got, want := staleNames(t, e, tmp), []string{rel + sessionA, "old-file"}; !slices.Equal(got, want) {
		t.Errorf("stale = %q, want %q", got, want)
	}
	if len(e.RefusedFolders) != 0 {
		t.Errorf("refused = %+v", e.RefusedFolders)
	}

	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	if o.Status != Ran || o.Command != tmpCommand(2, "") {
		t.Errorf("outcome = %+v", o)
	}
	checkKept(t, claude, map[string]bool{
		"-Users-me-Code-app/" + sessionA:                  false,
		"-Users-me-Code-app":                              true,
		"-Users-me-Code-app/not-a-session":                true,
		"-Users-me-Code-app/" + strings.ToUpper(sessionB): true,
		"-Users-me-Code-app/" + sessionB + ".json":        true,
		"bundled-skills":                                  true,
		"cache-state.json":                                true,
	})
}

func TestTmpDirKeepsAClaudeSessionWithAnOpenFile(t *testing.T) {
	r, tmp, project, insp := claudeSetup(t)
	session := filepath.Join(project, sessionA)
	mkfile(t, filepath.Join(session, "tasks", "out.log"), "x")
	mkfile(t, filepath.Join(session, "scratchpad", "old.txt"), "x")
	mkfile(t, filepath.Join(session, "scratchpad", "old-dir", "file"), "x")
	mkfile(t, filepath.Join(session, "scratchpad", "open.txt"), "x")
	insp.use(procs.UseOpen, filepath.Join(session, "tasks", "out.log"), filepath.Join(session, "scratchpad", "open.txt"))
	ctx := context.Background()

	listed := r.List(ctx, nil)
	e := tmpEntryOf(t, r)
	rel := claudeName() + "/-Users-me-Code-app/" + sessionA
	want := []string{rel + "/scratchpad/old-dir", rel + "/scratchpad/old.txt"}
	if got := staleNames(t, e, tmp); !slices.Equal(got, want) {
		t.Errorf("stale = %q, want %q", got, want)
	}
	refused := map[string]string{
		rel:                          "in use by tool (PID 42), which has tasks/out.log open",
		rel + "/scratchpad/open.txt": "in use by tool (PID 42), which has it open",
	}
	if got := refusedRels(t, e, tmp); !maps.Equal(got, refused) {
		t.Errorf("refused = %q, want %q", got, refused)
	}

	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	if o.Status != Ran || o.Command != tmpCommand(2, "") {
		t.Errorf("outcome = %+v", o)
	}
	checkKept(t, session, map[string]bool{
		"tasks/out.log":       true,
		"scratchpad":          true,
		"scratchpad/open.txt": true,
		"scratchpad/old.txt":  false,
		"scratchpad/old-dir":  false,
	})
}

func TestTmpDirDeletesOldScratchpadEntriesOfARecentSession(t *testing.T) {
	r, tmp, project, _ := claudeSetup(t)
	session := filepath.Join(project, sessionA)
	mkfile(t, filepath.Join(session, "scratchpad", "old.txt"), "x")
	mkfile(t, filepath.Join(session, "scratchpad", "new.txt"), "x")
	mkfile(t, filepath.Join(session, "tasks", "out.log"), "x")
	touchRecent(t, r, filepath.Join(session, "scratchpad", "new.txt"))
	touchRecent(t, r, session)
	ctx := context.Background()

	listed := r.List(ctx, nil)
	e := tmpEntryOf(t, r)
	rel := claudeName() + "/-Users-me-Code-app/" + sessionA
	if got, want := staleNames(t, e, tmp), []string{rel + "/scratchpad/old.txt"}; !slices.Equal(got, want) {
		t.Errorf("stale = %q, want %q", got, want)
	}
	if len(e.RefusedFolders) != 0 {
		t.Errorf("refused = %+v", e.RefusedFolders)
	}
	if e.Note != "kept without checks: 2 changed in the last 24 hours, 0 managed by the system" {
		t.Errorf("note = %q", e.Note)
	}

	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	if o.Status != Ran || o.Command != tmpCommand(1, "") {
		t.Errorf("outcome = %+v", o)
	}
	checkKept(t, session, map[string]bool{
		"scratchpad/old.txt": false,
		"scratchpad/new.txt": true,
		"tasks/out.log":      true,
	})
}

func TestTmpDirRefusesAClaudeSessionWhoseParentBecameASymlink(t *testing.T) {
	// victim is a folder outside the temporary directory
	// with the same session folder in it.
	makeVictim := func(t *testing.T, r Runner) string {
		victim := filepath.Join(r.Home, "victim")
		mkfile(t, filepath.Join(victim, sessionA, "scratchpad", "keep"), "keep")
		return victim
	}
	swap := func(t *testing.T, project, victim string) {
		if err := os.Rename(project, project+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, project); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("before the deletion", func(t *testing.T) {
		r, tmp, project, _ := claudeSetup(t)
		mkfile(t, filepath.Join(project, sessionA, "scratchpad", "old"), "x")
		victim := makeVictim(t, r)
		ctx := context.Background()
		listed := r.List(ctx, nil)

		swap(t, project, victim)
		o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
		rel := claudeName() + "/-Users-me-Code-app"
		want := map[string]string{rel + "/" + sessionA: "its folder " + rel + " is a symlink"}
		if got := refusedRels(t, o.Entry, tmp); !maps.Equal(got, want) {
			t.Errorf("refused = %q, want %q", got, want)
		}
		if o.Command != tmpCommand(0, "") {
			t.Errorf("outcome = %+v", o)
		}
		checkKept(t, victim, map[string]bool{sessionA + "/scratchpad/keep": true})
		checkKept(t, project+".old", map[string]bool{sessionA + "/scratchpad/old": true})
	})

	t.Run("after the final check", func(t *testing.T) {
		r, tmp, project, insp := claudeSetup(t)
		mkfile(t, filepath.Join(project, sessionA, "scratchpad", "old"), "x")
		victim := makeVictim(t, r)
		ctx := context.Background()
		listed := r.List(ctx, nil)

		// The process list runs after the checks of the open folders
		// and before the deletion.
		insp.onSnapshot = func() { swap(t, project, victim) }
		o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
		rel := claudeName() + "/-Users-me-Code-app/" + sessionA
		want := map[string]string{rel: "a folder that holds it was replaced after plonge checked it"}
		if got := refusedRels(t, o.Entry, tmp); !maps.Equal(got, want) {
			t.Errorf("refused = %q, want %q", got, want)
		}
		checkKept(t, victim, map[string]bool{sessionA + "/scratchpad/keep": true})
		checkKept(t, project+".old", map[string]bool{sessionA + "/scratchpad/old": true})
	})
}

func TestTmpDirLeavesClaudeFoldersOfOtherUsers(t *testing.T) {
	for name, foreign := range map[string]bool{"owned by another user": true, "owned by the current user": false} {
		t.Run(name, func(t *testing.T) {
			r, tmp, _ := tmpSetup(t)
			other := "claude-" + strconv.Itoa(os.Getuid()+1)
			mkfile(t, filepath.Join(tmp, other, "-Users-them-app", sessionA, "scratchpad", "old"), "x")
			if foreign {
				r.statHook = foreignStat(other, "")
			}
			ctx := context.Background()

			e := tmpEntryOf(t, r)
			if len(e.stale) != 0 || len(e.RefusedFolders) != 0 {
				t.Errorf("entry = %+v", e)
			}
			// A listed folder of another user is refused when the rule applies.
			e.stale = []string{filepath.Join(tmp, other), filepath.Join(tmp, other, "-Users-them-app", sessionA)}
			o := tmpOutcome(t, r.Clean(ctx, []Entry{e}, Options{Apply: true}))
			if o.Command != tmpCommand(0, "") || len(o.RefusedFolders) != 2 {
				t.Errorf("outcome = %+v", o)
			}
			checkKept(t, tmp, map[string]bool{other + "/-Users-them-app/" + sessionA + "/scratchpad/old": true})
		})
	}
}

func TestTmpDirApplyRefusesPathsOutsideTheShape(t *testing.T) {
	r, _, project, _ := claudeSetup(t)
	mkfile(t, filepath.Join(project, "not-a-session", "file"), "x")
	mkfile(t, filepath.Join(project, sessionA, "tasks", "out.log"), "x")
	ctx := context.Background()
	e := tmpEntryOf(t, r)

	// A listed entry that the rule would not select is refused when it applies.
	e.stale = []string{filepath.Join(project, "not-a-session"), filepath.Join(project, sessionA, "tasks")}
	o := tmpOutcome(t, r.Clean(ctx, []Entry{e}, Options{Apply: true}))
	if o.Command != tmpCommand(0, "") || len(o.RefusedFolders) != 2 {
		t.Errorf("outcome = %+v", o)
	}
	for _, f := range o.RefusedFolders {
		if f.Reason != "is not an entry that the rule selects" {
			t.Errorf("refusal of %s = %q", f.Path, f.Reason)
		}
	}
	checkKept(t, project, map[string]bool{"not-a-session/file": true, sessionA + "/tasks/out.log": true})
}

func TestTmpShape(t *testing.T) {
	c := claudeName()
	for rel, want := range map[string]bool{
		"build-123":                            true,
		c + "/p/" + sessionA:                   true,
		c + "/p/" + sessionA + "/scratchpad/x": true,
		c:                                      false, "claude-0": false, "claude-x": true,
		c + "/p":                                false,
		c + "/p/" + sessionA + "/tasks":         false,
		c + "/p/" + sessionA + "/tasks/x":       false,
		c + "/p/not-a-uuid":                     false,
		c + "/p/" + strings.ToUpper(sessionA):   false,
		"claude-0/p/" + sessionA:                os.Getuid() == 0,
		"a/b":                                   false,
		"..":                                    false,
		c + "/../" + sessionA:                   false,
		c + "/p/" + sessionA + "/scratchpad/..": false,
	} {
		if got := tmpShape(rel); got != want {
			t.Errorf("tmpShape(%q) = %v, want %v", rel, got, want)
		}
	}
}

// secondRoot makes a directory beside the fake temporary directory
// and a symlink to it, as /tmp is a symlink to /private/tmp on macOS,
// and makes the symlink the rule's second directory.
// It returns the resolved directory.
func secondRoot(t *testing.T, r *Runner) string {
	t.Helper()
	dir := filepath.Join(r.Home, "private-tmp")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(r.Home, "tmp-link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	r.ClaudeTmpDir, r.ClaudeTmpTarget = link, dir
	return dir
}

func TestTmpDirReadsClaudeInTheSecondDirectory(t *testing.T) {
	r, tmp, _ := tmpSetup(t)
	second := secondRoot(t, &r)
	project := filepath.Join(second, claudeName(), "-Users-me-app")
	mkfile(t, filepath.Join(project, sessionA, "scratchpad", "old"), "x")
	mkfile(t, filepath.Join(project, sessionB, "scratchpad", "old"), "x")
	mkfile(t, filepath.Join(project, sessionB, "scratchpad", "new"), "x")
	touchRecent(t, r, filepath.Join(project, sessionB, "scratchpad", "new"))
	// Other entries in the second directory stay, however old they are.
	mkfile(t, filepath.Join(second, "other-old", "file"), "x")
	mkfile(t, filepath.Join(second, "old-file"), "x")
	mkfile(t, filepath.Join(tmp, "old-file"), "x")
	ctx := context.Background()

	listed := r.List(ctx, nil)
	e := tmpEntryOf(t, r)
	want := []string{filepath.Join(tmp, "old-file"), filepath.Join(project, sessionA), filepath.Join(project, sessionB, "scratchpad", "old")}
	if !slices.Equal(e.stale, want) {
		t.Errorf("stale = %q, want %q", e.stale, want)
	}
	wantRefused := map[string]string{sessionB: "holds scratchpad/new, which changed in the last 24 hours"}
	if got := refusedReasons(e); !maps.Equal(got, wantRefused) {
		t.Errorf("refused = %q, want %q", got, wantRefused)
	}
	if note := "; also read " + claudeName() + " in " + r.tilde(second); !strings.HasSuffix(e.Note, note) {
		t.Errorf("note = %q, want it to end with %q", e.Note, note)
	}

	// A listed entry in the second directory outside claude-<uid> is refused.
	for i := range listed {
		if listed[i].ID == "tmpdir" {
			listed[i].stale = append(slices.Clone(listed[i].stale), filepath.Join(second, "other-old"))
		}
	}
	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	if o.Status != Ran || o.Command != tmpCommand(3, "the temporary directory and in "+r.tilde(filepath.Join(second, claudeName()))) {
		t.Errorf("outcome = %+v", o)
	}
	if got := refusedReasons(o.Entry)["other-old"]; got != "is not an entry that the rule selects" {
		t.Errorf("refusal of other-old = %q", got)
	}
	checkKept(t, second, map[string]bool{
		"other-old": true,
		"old-file":  true,
		claudeName() + "/-Users-me-app/" + sessionA:                     false,
		claudeName() + "/-Users-me-app/" + sessionB + "/scratchpad/old": false,
		claudeName() + "/-Users-me-app/" + sessionB + "/scratchpad/new": true,
	})
	checkKept(t, tmp, map[string]bool{"old-file": false})
}

func TestTmpDirReadsTheSameDirectoryOnce(t *testing.T) {
	for name, link := range map[string]bool{"same path": false, "symlink to it": true} {
		t.Run(name, func(t *testing.T) {
			r, tmp, project, _ := claudeSetup(t)
			mkfile(t, filepath.Join(project, sessionA, "scratchpad", "old"), "x")
			r.ClaudeTmpDir, r.ClaudeTmpTarget = tmp, ""
			if link {
				r.ClaudeTmpDir = filepath.Join(r.Home, "tmp-link")
				if err := os.Symlink(tmp, r.ClaudeTmpDir); err != nil {
					t.Fatal(err)
				}
			}
			e := tmpEntryOf(t, r)
			if want := []string{filepath.Join(project, sessionA)}; !slices.Equal(e.stale, want) {
				t.Errorf("stale = %q, want %q", e.stale, want)
			}
			if strings.Contains(e.Note, "also read") || strings.Contains(e.Note, "did not read") {
				t.Errorf("note = %q", e.Note)
			}
		})
	}
}

func TestTmpDirSkipsASecondDirectoryThatResolvesElsewhere(t *testing.T) {
	r, _, _ := tmpSetup(t)
	expected := secondRoot(t, &r)
	mkfile(t, filepath.Join(expected, claudeName(), "-p", sessionA, "file"), "x")
	// The second directory is a symlink to a folder that is not the one
	// that it must resolve to.
	victim := filepath.Join(r.Home, "victim")
	session := filepath.Join(victim, claudeName(), "-p", sessionB)
	mkfile(t, filepath.Join(session, "scratchpad", "keep"), "keep")
	if err := os.Remove(r.ClaudeTmpDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, r.ClaudeTmpDir); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	e := tmpEntryOf(t, r)
	if len(e.stale) != 0 || len(e.RefusedFolders) != 0 {
		t.Errorf("entry = %+v", e)
	}
	note := "; did not read " + r.tilde(r.ClaudeTmpDir) + ": it resolves to " + r.tilde(victim) + ", not " + r.tilde(expected)
	if !strings.HasSuffix(e.Note, note) {
		t.Errorf("note = %q, want it to end with %q", e.Note, note)
	}

	// A listed session there is refused when the rule applies.
	e.stale = []string{session}
	o := tmpOutcome(t, r.Clean(ctx, []Entry{e}, Options{Apply: true}))
	if got := refusedReasons(o.Entry)[sessionB]; got != "is not an entry that the rule selects" || o.Command != tmpCommand(0, "") {
		t.Errorf("refusal = %q, outcome = %+v", got, o)
	}
	checkKept(t, session, map[string]bool{"scratchpad/keep": true})
	checkKept(t, expected, map[string]bool{claudeName() + "/-p/" + sessionA + "/file": true})
}

func TestClaudeTmp(t *testing.T) {
	for _, tc := range []struct{ goos, env, dir, target string }{
		{"darwin", "", "/tmp", "/private/tmp"},
		{"linux", "", "/tmp", "/tmp"},
		{"darwin", "/Users/me/ctmp", "/Users/me/ctmp", ""},
		{"linux", "/run/user/1000/claude", "/run/user/1000/claude", ""},
		{"windows", "", "", ""},
		{"windows", `C:\tmp`, "", ""},
	} {
		dir, target := claudeTmp(tc.goos, tc.env)
		if dir != tc.dir || target != tc.target {
			t.Errorf("claudeTmp(%q, %q) = %q, %q, want %q, %q", tc.goos, tc.env, dir, target, tc.dir, tc.target)
		}
	}
}

func TestTmpDirKeepsEntriesInANestedRepository(t *testing.T) {
	for _, at := range []string{"project", "session"} {
		t.Run(at, func(t *testing.T) {
			r, tmp, project, _ := claudeSetup(t)
			session := filepath.Join(project, sessionA)
			mkfile(t, filepath.Join(session, "scratchpad", "tracked.txt"), "x")
			mkfile(t, filepath.Join(session, "tasks", "out.log"), "x")
			repo := project
			if at == "session" {
				repo = session
			}
			mkfile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
			ctx := context.Background()

			e := tmpEntryOf(t, r)
			if len(e.stale) != 0 {
				t.Errorf("stale = %q", e.stale)
			}
			rel := claudeName() + "/-Users-me-Code-app/" + sessionA
			got := refusedRels(t, e, tmp)
			if want := "is in the Git repository at " + r.tilde(repo); got[rel+"/scratchpad/tracked.txt"] != want {
				t.Errorf("refusal of the scratchpad entry = %q, want %q", got[rel+"/scratchpad/tracked.txt"], want)
			}
			if got[rel] == "" {
				t.Errorf("session not refused: %q", got)
			}

			// A listed scratchpad entry is refused when the rule applies.
			e.stale = []string{filepath.Join(session, "scratchpad", "tracked.txt")}
			o := tmpOutcome(t, r.Clean(ctx, []Entry{e}, Options{Apply: true}))
			if o.Command != tmpCommand(0, "") {
				t.Errorf("outcome = %+v", o)
			}
			checkKept(t, session, map[string]bool{"scratchpad/tracked.txt": true})
		})
	}
}

func TestTmpDirRefusesAClaudeFolderThatItCannotList(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		r, tmp, _ := tmpSetup(t)
		target := filepath.Join(r.Home, "elsewhere")
		mkfile(t, filepath.Join(target, "-p", sessionA, "scratchpad", "old"), "x")
		if err := os.Symlink(target, filepath.Join(tmp, claudeName())); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		e := tmpEntryOf(t, r)
		want := map[string]string{claudeName(): "its folder " + claudeName() + " is a symlink"}
		if got := refusedReasons(e); len(e.stale) != 0 || !maps.Equal(got, want) {
			t.Errorf("stale = %q, refused = %q, want %q", e.stale, got, want)
		}
		// The whole folder is refused when the rule applies.
		e.stale = []string{filepath.Join(tmp, claudeName())}
		o := tmpOutcome(t, r.Clean(ctx, []Entry{e}, Options{Apply: true}))
		if got := refusedReasons(o.Entry)[claudeName()]; got != "is not an entry that the rule selects" {
			t.Errorf("refusal = %q", got)
		}
		checkKept(t, target, map[string]bool{"-p/" + sessionA + "/scratchpad/old": true})
	})
	t.Run("unreadable project", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root can read any folder")
		}
		r, tmp, project, _ := claudeSetup(t)
		mkfile(t, filepath.Join(project, sessionA, "file"), "x")
		if err := os.Chmod(project, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(project, 0o700) })
		e := tmpEntryOf(t, r)
		got := refusedRels(t, e, tmp)
		if len(e.stale) != 0 || len(got) != 1 || !strings.Contains(got[claudeName()+"/-Users-me-Code-app"], "permission denied") {
			t.Errorf("stale = %q, refused = %q", e.stale, got)
		}
	})
	t.Run("unreadable scratchpad", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root can read any folder")
		}
		r, tmp, project, insp := claudeSetup(t)
		session := filepath.Join(project, sessionA)
		mkfile(t, filepath.Join(session, "tasks", "out.log"), "x")
		mkfile(t, filepath.Join(session, "scratchpad", "old"), "x")
		insp.use(procs.UseOpen, filepath.Join(session, "tasks", "out.log"))
		if err := os.Chmod(filepath.Join(session, "scratchpad"), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(filepath.Join(session, "scratchpad"), 0o700) })
		e := tmpEntryOf(t, r)
		rel := claudeName() + "/-Users-me-Code-app/" + sessionA
		got := refusedRels(t, e, tmp)
		if len(e.stale) != 0 || !strings.Contains(got[rel+"/scratchpad"], "permission denied") {
			t.Errorf("stale = %q, refused = %q", e.stale, got)
		}
	})
}

func TestTmpDirExcludesEntriesThatHoldTheOtherRoot(t *testing.T) {
	r, tmp, _ := tmpSetup(t)
	inner := filepath.Join(tmp, "ctmp")
	session := filepath.Join(inner, claudeName(), "-p", sessionA)
	mkfile(t, filepath.Join(session, "scratchpad", "old"), "x")
	mkfile(t, filepath.Join(inner, "unrelated"), "x")
	mkfile(t, filepath.Join(inner, claudeName(), "beside-projects"), "x")
	r.ClaudeTmpDir, r.ClaudeTmpTarget = inner, ""
	ctx := context.Background()

	listed := r.List(ctx, nil)
	e := tmpEntryOf(t, r)
	if want := []string{session}; !slices.Equal(e.stale, want) {
		t.Errorf("stale = %q, want %q", e.stale, want)
	}
	want := map[string]string{"ctmp": "is " + r.tilde(inner) + ", which the rule also reads"}
	if got := refusedReasons(e); !maps.Equal(got, want) {
		t.Errorf("refused = %q, want %q", got, want)
	}
	// A listed entry that holds the other root is refused when the rule applies.
	for i := range listed {
		if listed[i].ID == "tmpdir" {
			listed[i].stale = append(slices.Clone(listed[i].stale), inner)
		}
	}
	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	if got := refusedReasons(o.Entry); !maps.Equal(got, want) || o.Command != tmpCommand(1, r.tilde(filepath.Join(inner, claudeName()))) {
		t.Errorf("refused = %q, outcome = %+v", got, o)
	}
	checkKept(t, inner, map[string]bool{"unrelated": true, claudeName() + "/beside-projects": true, claudeName() + "/-p/" + sessionA: false})
}

func TestTmpDirChecksTheTargetWhenTmpIsBothRoots(t *testing.T) {
	r, tmp, project, _ := claudeSetup(t)
	session := filepath.Join(project, sessionA)
	mkfile(t, filepath.Join(session, "scratchpad", "old"), "x")
	mkfile(t, filepath.Join(tmp, "old-file"), "x")
	link := filepath.Join(r.Home, "tmp-link")
	if err := os.Symlink(tmp, link); err != nil {
		t.Fatal(err)
	}
	// The temporary directory and Claude Code's directory are both the link,
	// which does not resolve to the folder that it must.
	expected := filepath.Join(r.Home, "private-tmp")
	r.TmpDir, r.ClaudeTmpDir, r.ClaudeTmpTarget = link, link, expected
	ctx := context.Background()

	listed := r.List(ctx, nil)
	e := tmpEntryOf(t, r)
	why := "it resolves to " + r.tilde(tmp) + ", not " + r.tilde(expected)
	if note := "; did not read " + r.tilde(link) + ": " + why; !strings.HasSuffix(e.Note, note) {
		t.Errorf("note = %q, want it to end with %q", e.Note, note)
	}
	// The rest of the temporary directory is read as before.
	if want := []string{filepath.Join(tmp, "old-file")}; !slices.Equal(e.stale, want) {
		t.Errorf("stale = %q, want %q", e.stale, want)
	}
	want := map[string]string{claudeName(): "is in " + r.tilde(link) + ", which " + why}
	if got := refusedRels(t, e, tmp); !maps.Equal(got, want) {
		t.Errorf("refused = %q, want %q", got, want)
	}

	// A listed session there is refused when the rule applies.
	for i := range listed {
		if listed[i].ID == "tmpdir" {
			listed[i].stale = append(slices.Clone(listed[i].stale), session)
		}
	}
	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	rel := claudeName() + "/-Users-me-Code-app/" + sessionA
	if got := refusedRels(t, o.Entry, tmp)[rel]; got != "is not an entry that the rule selects" || o.Command != tmpCommand(1, "") {
		t.Errorf("refusal = %q, outcome = %+v", got, o)
	}
	checkKept(t, session, map[string]bool{"scratchpad/old": true})
}

func TestTmpDirMatchesEverySpellingOfTheSameRoot(t *testing.T) {
	r, tmp, project, insp := claudeSetup(t)
	mkfile(t, filepath.Join(project, sessionA, "scratchpad", "old"), "x")
	link := filepath.Join(r.Home, "claude-tmp")
	if err := os.Symlink(tmp, link); err != nil {
		t.Fatal(err)
	}
	r.ClaudeTmpDir, r.ClaudeTmpTarget = link, ""
	// A process names the session through Claude Code's spelling
	// of the temporary directory.
	insp.use(procs.UseArgs, filepath.Join(link, claudeName(), "-Users-me-Code-app", sessionA, "scratchpad", "old"))
	e := tmpEntryOf(t, r)
	rel := claudeName() + "/-Users-me-Code-app/" + sessionA
	got := refusedRels(t, e, tmp)
	if len(e.stale) != 0 || !strings.Contains(got[rel], "whose command line names") {
		t.Errorf("stale = %q, refused = %q", e.stale, got)
	}
}

func TestTmpDirApplyRefusesASessionThatIsAFile(t *testing.T) {
	r, tmp, project, _ := claudeSetup(t)
	mkfile(t, filepath.Join(project, sessionA), "not a folder")
	ctx := context.Background()
	e := tmpEntryOf(t, r)
	if len(e.stale) != 0 || len(e.RefusedFolders) != 0 {
		t.Errorf("entry = %+v", e)
	}
	e.stale = []string{filepath.Join(project, sessionA)}
	o := tmpOutcome(t, r.Clean(ctx, []Entry{e}, Options{Apply: true}))
	rel := claudeName() + "/-Users-me-Code-app/" + sessionA
	if got := refusedRels(t, o.Entry, tmp); got[rel] != "is not a folder" {
		t.Errorf("refused = %q", got)
	}
	checkKept(t, project, map[string]bool{sessionA: true})
}

func TestTmpDirApplyRefusesAParentMovedWhilePlongeMeasures(t *testing.T) {
	r, tmp, project, _ := claudeSetup(t)
	session := filepath.Join(project, sessionA)
	mkfile(t, filepath.Join(session, "scratchpad", "old"), "x")
	victim := filepath.Join(r.Home, "victim")
	mkfile(t, filepath.Join(victim, sessionA, "scratchpad", "keep"), "keep")
	ctx := context.Background()
	listed := r.List(ctx, nil)

	// While plonge measures the session, its project folder
	// becomes a symlink to another folder with the same session.
	moved := false
	tmpDiskUsage = func(path string, keep ...string) int64 {
		if path == session && !moved {
			moved = true
			if err := os.Rename(project, project+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(victim, project); err != nil {
				t.Fatal(err)
			}
		}
		return scan.DiskUsage(path, keep...)
	}
	t.Cleanup(func() { tmpDiskUsage = scan.DiskUsage })

	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	rel := claudeName() + "/-Users-me-Code-app/" + sessionA
	want := map[string]string{rel: "a folder that holds it was replaced after plonge checked it"}
	if got := refusedRels(t, o.Entry, tmp); !moved || !maps.Equal(got, want) {
		t.Errorf("moved = %v, refused = %q, want %q", moved, got, want)
	}
	if o.Command != tmpCommand(0, "") || o.Bytes != 0 {
		t.Errorf("outcome = %+v", o)
	}
	checkKept(t, victim, map[string]bool{sessionA + "/scratchpad/keep": true})
	checkKept(t, project+".old", map[string]bool{sessionA + "/scratchpad/old": true})
}

// caseInsensitive reports whether the file system that holds dir
// finds a name in another case.
func caseInsensitive(t *testing.T, dir string) bool {
	t.Helper()
	probe := filepath.Join(dir, "case-probe")
	if err := os.Mkdir(probe, 0o700); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(probe)
	_, err := os.Stat(filepath.Join(dir, "CASE-PROBE"))
	return err == nil
}

func TestTmpDirComparesRootsByIdentity(t *testing.T) {
	t.Run("refused second directory", func(t *testing.T) {
		r, tmp, _ := tmpSetup(t)
		inner := filepath.Join(tmp, "ctmp")
		mkfile(t, filepath.Join(inner, "unrelated"), "x")
		// Claude Code's directory is in the temporary directory,
		// and fails its target check, so the rule does not read it.
		r.ClaudeTmpDir, r.ClaudeTmpTarget = inner, filepath.Join(r.Home, "private-tmp")
		ctx := context.Background()
		e := tmpEntryOf(t, r)
		want := map[string]string{"ctmp": "is " + r.tilde(inner) + ", which the rule reserves for Claude Code"}
		if got := refusedReasons(e); len(e.stale) != 0 || !maps.Equal(got, want) {
			t.Errorf("stale = %q, refused = %q, want %q", e.stale, got, want)
		}
		e.stale = []string{inner}
		o := tmpOutcome(t, r.Clean(ctx, []Entry{e}, Options{Apply: true}))
		if got := refusedReasons(o.Entry); !maps.Equal(got, want) {
			t.Errorf("apply refused = %q, want %q", got, want)
		}
		checkKept(t, inner, map[string]bool{"unrelated": true})
	})
	t.Run("other case", func(t *testing.T) {
		r, tmp, _ := tmpSetup(t)
		if !caseInsensitive(t, tmp) {
			t.Skip("the file system is case-sensitive")
		}
		inner := filepath.Join(tmp, "ctmp")
		mkfile(t, filepath.Join(inner, claudeName(), "-p", sessionA, "scratchpad", "old"), "x")
		mkfile(t, filepath.Join(inner, "unrelated"), "x")
		// The second directory names the folder ctmp in another case,
		// so its path is not a prefix of the entry's.
		r.ClaudeTmpDir, r.ClaudeTmpTarget = filepath.Join(tmp, "CTMP"), ""
		ctx := context.Background()
		e := tmpEntryOf(t, r)
		if got := refusedReasons(e)["ctmp"]; !strings.Contains(got, "which the rule also reads") {
			t.Errorf("refused = %q", refusedReasons(e))
		}
		for _, p := range e.stale {
			if p == inner {
				t.Errorf("stale = %q", e.stale)
			}
		}
		e.stale = []string{inner}
		o := tmpOutcome(t, r.Clean(ctx, []Entry{e}, Options{Apply: true}))
		if got := refusedReasons(o.Entry)["ctmp"]; !strings.Contains(got, "which the rule also reads") {
			t.Errorf("apply refused = %q", refusedReasons(o.Entry))
		}
		checkKept(t, inner, map[string]bool{"unrelated": true})
	})
}

func TestTmpDirLeavesClaudeFoldersInAnotherCase(t *testing.T) {
	r, tmp, _ := tmpSetup(t)
	upper := strings.ToUpper(claudeName())
	mkfile(t, filepath.Join(tmp, upper, "-p", sessionA, "scratchpad", "old"), "x")
	ctx := context.Background()
	e := tmpEntryOf(t, r)
	if len(e.stale) != 0 || len(e.RefusedFolders) != 0 {
		t.Errorf("entry = %+v", e)
	}
	e.stale = []string{filepath.Join(tmp, upper), filepath.Join(tmp, upper, "-p", sessionA)}
	o := tmpOutcome(t, r.Clean(ctx, []Entry{e}, Options{Apply: true}))
	if o.Command != tmpCommand(0, "") || len(o.RefusedFolders) != 2 {
		t.Errorf("outcome = %+v", o)
	}
	checkKept(t, tmp, map[string]bool{upper + "/-p/" + sessionA + "/scratchpad/old": true})
}

func TestTmpDirKeepsEntriesInABareRepository(t *testing.T) {
	r, tmp, _ := tmpSetup(t)
	// claude-<uid> is a bare repository, and refs/<uuid> has the shape
	// of a session folder.
	claude := filepath.Join(tmp, claudeName())
	mkfile(t, filepath.Join(claude, "HEAD"), "ref: refs/heads/main\n")
	if err := os.MkdirAll(filepath.Join(claude, "objects"), 0o700); err != nil {
		t.Fatal(err)
	}
	ref := filepath.Join(claude, "refs", sessionA)
	mkfile(t, filepath.Join(ref, "main"), "0123456789012345678901234567890123456789\n")
	ctx := context.Background()

	e := tmpEntryOf(t, r)
	want := "is in the Git directory at " + r.tilde(claude)
	if got := refusedRels(t, e, tmp)[claudeName()+"/refs/"+sessionA]; len(e.stale) != 0 || got != want {
		t.Errorf("stale = %q, refusal = %q, want %q", e.stale, got, want)
	}
	e.stale = []string{ref}
	o := tmpOutcome(t, r.Clean(ctx, []Entry{e}, Options{Apply: true}))
	if got := refusedRels(t, o.Entry, tmp)[claudeName()+"/refs/"+sessionA]; got != want {
		t.Errorf("apply refusal = %q, want %q", got, want)
	}
	checkKept(t, ref, map[string]bool{"main": true})
}

func TestTmpDirApplyRefusesARepositoryMadeWhilePlongeMeasures(t *testing.T) {
	r, tmp, project, _ := claudeSetup(t)
	session := filepath.Join(project, sessionA)
	mkfile(t, filepath.Join(session, "scratchpad", "old"), "x")
	ctx := context.Background()
	listed := r.List(ctx, nil)

	// While plonge measures the session, a program runs git init
	// in its project folder.
	tmpDiskUsage = func(path string, keep ...string) int64 {
		if path == session {
			mkfile(t, filepath.Join(project, ".git", "HEAD"), "ref: refs/heads/main\n")
		}
		return scan.DiskUsage(path, keep...)
	}
	t.Cleanup(func() { tmpDiskUsage = scan.DiskUsage })

	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	rel := claudeName() + "/-Users-me-Code-app/" + sessionA
	want := map[string]string{rel: "is in the Git repository at " + r.tilde(project)}
	if got := refusedRels(t, o.Entry, tmp); !maps.Equal(got, want) || o.Command != tmpCommand(0, "") {
		t.Errorf("refused = %q, want %q, outcome = %+v", got, want, o)
	}
	checkKept(t, session, map[string]bool{"scratchpad/old": true})
}

func TestTmpDirNotesWhatItReadInTheSecondDirectory(t *testing.T) {
	t.Run("no claude folder", func(t *testing.T) {
		r, _, _ := tmpSetup(t)
		second := secondRoot(t, &r)
		e := tmpEntryOf(t, r)
		if note := "; found no " + claudeName() + " in " + r.tilde(second); !strings.HasSuffix(e.Note, note) {
			t.Errorf("note = %q, want it to end with %q", e.Note, note)
		}
	})
	t.Run("unreadable claude folder", func(t *testing.T) {
		r, _, _ := tmpSetup(t)
		second := secondRoot(t, &r)
		if err := os.Symlink(r.Home, filepath.Join(second, claudeName())); err != nil {
			t.Fatal(err)
		}
		e := tmpEntryOf(t, r)
		if strings.Contains(e.Note, "also read") || strings.Contains(e.Note, "found no") {
			t.Errorf("note = %q", e.Note)
		}
		want := map[string]string{claudeName(): "its folder " + claudeName() + " is a symlink"}
		if got := refusedReasons(e); !maps.Equal(got, want) {
			t.Errorf("refused = %q, want %q", got, want)
		}
	})
}

func TestTmpCheckRequiresAFolderOnTheStatThatGivesTheIdentity(t *testing.T) {
	r, tmp, _ := tmpSetup(t)
	mkfile(t, filepath.Join(tmp, "file"), "x")
	d, err := openTmpDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	pol := r.tmpPolicy(d, "file", r.clock().Add(-r.TmpAge), nil)
	pol.folder = true
	ids := map[string]fileID{}
	if reason := r.tmpCheck(d.root, "file", "", pol, ids); reason != "is not a folder" || len(ids) != 0 {
		t.Errorf("reason = %q, ids = %v", reason, ids)
	}
	if reason := r.tmpCheck(d.root, "missing", "", pol, ids); !strings.HasPrefix(reason, "cannot check: ") || len(ids) != 0 {
		t.Errorf("reason = %q, ids = %v", reason, ids)
	}
}

func TestTmpDirKeepsTheSecondRootInAMainScratchpad(t *testing.T) {
	r, tmp, project, insp := claudeSetup(t)
	session := filepath.Join(project, sessionA)
	scratchpad := filepath.Join(session, "scratchpad")
	mkfile(t, filepath.Join(scratchpad, "unrelated"), "x")
	mkfile(t, filepath.Join(session, "tasks", "out.log"), "x")
	insp.use(procs.UseOpen, filepath.Join(session, "tasks", "out.log"))
	// Claude Code's directory is the scratchpad of a session
	// in the temporary directory.
	r.ClaudeTmpDir, r.ClaudeTmpTarget = scratchpad, ""
	ctx := context.Background()

	listed := r.List(ctx, nil)
	e := tmpEntryOf(t, r)
	if len(e.stale) != 0 {
		t.Errorf("stale = %q", e.stale)
	}
	rel := claudeName() + "/-Users-me-Code-app/" + sessionA
	got := refusedRels(t, e, tmp)
	if want := "its folder " + rel + "/scratchpad is " + r.tilde(scratchpad) + ", which the rule also reads"; got[rel+"/scratchpad"] != want {
		t.Errorf("refusal of the scratchpad = %q, want %q", got[rel+"/scratchpad"], want)
	}

	// A listed file in that scratchpad is refused when the rule applies.
	for i := range listed {
		if listed[i].ID == "tmpdir" {
			listed[i].stale = append(slices.Clone(listed[i].stale), filepath.Join(scratchpad, "unrelated"))
		}
	}
	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	if got := refusedRels(t, o.Entry, tmp)[rel+"/scratchpad/unrelated"]; !strings.Contains(got, "which the rule also reads") || o.Command != tmpCommand(0, "") {
		t.Errorf("refusal = %q, outcome = %+v", got, o)
	}
	checkKept(t, scratchpad, map[string]bool{"unrelated": true})
}

func TestTmpDirApplyResolvesTheSecondRootAgainAfterSizing(t *testing.T) {
	r, tmp, project, _ := claudeSetup(t)
	session := filepath.Join(project, sessionA)
	mkfile(t, filepath.Join(session, "scratchpad", "unrelated"), "x")
	elsewhere := filepath.Join(r.Home, "claude-tmp")
	if err := os.Mkdir(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(r.Home, "claude-tmp-link")
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	r.ClaudeTmpDir, r.ClaudeTmpTarget = link, ""
	ctx := context.Background()
	listed := r.List(ctx, nil)
	if e := tmpEntryOf(t, r); !slices.Equal(e.stale, []string{session}) {
		t.Fatalf("stale = %q", e.stale)
	}

	// While plonge measures the session, Claude Code's directory
	// becomes the session's scratchpad.
	tmpDiskUsage = func(path string, keep ...string) int64 {
		if path == session {
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(session, "scratchpad"), link); err != nil {
				t.Fatal(err)
			}
		}
		return scan.DiskUsage(path, keep...)
	}
	t.Cleanup(func() { tmpDiskUsage = scan.DiskUsage })

	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	rel := claudeName() + "/-Users-me-Code-app/" + sessionA
	want := "Claude Code's directory " + r.tilde(link) + " changed while plonge checked it"
	if got := refusedRels(t, o.Entry, tmp)[rel]; got != want {
		t.Errorf("refusal = %q, want %q", got, want)
	}
	checkKept(t, session, map[string]bool{"scratchpad/unrelated": true})
}

func TestTmpDirGoesIntoNoClaudeFolderWhenTheSecondRootIsUncertain(t *testing.T) {
	r, tmp, project, _ := claudeSetup(t)
	session := filepath.Join(project, sessionA)
	mkfile(t, filepath.Join(session, "scratchpad", "old"), "x")
	mkfile(t, filepath.Join(tmp, "old-file"), "x")
	// Claude Code's directory cannot be resolved.
	missing := filepath.Join(r.Home, "missing")
	r.ClaudeTmpDir, r.ClaudeTmpTarget = missing, ""
	ctx := context.Background()

	listed := r.List(ctx, nil)
	e := tmpEntryOf(t, r)
	if want := []string{filepath.Join(tmp, "old-file")}; !slices.Equal(e.stale, want) {
		t.Errorf("stale = %q, want %q", e.stale, want)
	}
	got := refusedRels(t, e, tmp)[claudeName()]
	if !strings.HasPrefix(got, "is not read, because plonge cannot check Claude Code's directory "+r.tilde(missing)+": cannot resolve it") {
		t.Errorf("refusal = %q", got)
	}
	if !strings.Contains(e.Note, "did not read "+r.tilde(missing)+": cannot resolve it") {
		t.Errorf("note = %q", e.Note)
	}
	for i := range listed {
		if listed[i].ID == "tmpdir" {
			listed[i].stale = append(slices.Clone(listed[i].stale), session)
		}
	}
	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	rel := claudeName() + "/-Users-me-Code-app/" + sessionA
	if got := refusedRels(t, o.Entry, tmp)[rel]; got != "is not an entry that the rule selects" || o.Command != tmpCommand(1, "") {
		t.Errorf("refusal = %q, outcome = %+v", got, o)
	}
	checkKept(t, session, map[string]bool{"scratchpad/old": true})
}

func TestTmpDirReusesTheMainResolutionForTheSamePath(t *testing.T) {
	r, _, project, _ := claudeSetup(t)
	mkfile(t, filepath.Join(project, sessionA, "scratchpad", "old"), "x")
	// Both name the same path; plonge does not resolve it a second time.
	r.ClaudeTmpDir, r.ClaudeTmpTarget = r.TmpDir, ""
	e := tmpEntryOf(t, r)
	if want := []string{filepath.Join(project, sessionA)}; !slices.Equal(e.stale, want) {
		t.Errorf("stale = %q, want %q", e.stale, want)
	}
	if strings.Contains(e.Note, "did not read") || len(e.RefusedFolders) != 0 {
		t.Errorf("entry = %+v", e)
	}
}

func TestTmpDirMatchesAnOpenFileByIdentity(t *testing.T) {
	r, _, _ := tmpSetup(t)
	if !caseInsensitive(t, r.Home) {
		t.Skip("the file system is case-sensitive")
	}
	// Claude Code's directory is spelled in another case than on disk.
	onDisk := filepath.Join(r.Home, "ctmp")
	session := filepath.Join(onDisk, claudeName(), "-p", sessionA)
	mkfile(t, filepath.Join(session, "tasks", "out.log"), "x")
	r.ClaudeTmpDir, r.ClaudeTmpTarget = filepath.Join(r.Home, "CTMP"), ""
	insp := r.inspector.(*fakeProcs)
	// A process holds a file open under the spelling on disk.
	insp.use(procs.UseOpen, filepath.Join(session, "tasks", "out.log"))
	ctx := context.Background()

	listed := r.List(ctx, nil)
	e := tmpEntryOf(t, r)
	if len(e.stale) != 0 {
		t.Errorf("stale = %q", e.stale)
	}
	if len(e.RefusedFolders) != 1 || !strings.Contains(e.RefusedFolders[0].Reason, "in use by tool (PID 42), which has") {
		t.Errorf("refused = %+v", e.RefusedFolders)
	}

	// A listed session is refused for the same reason when the rule applies.
	alias := filepath.Join(r.ClaudeTmpDir, claudeName(), "-p", sessionA)
	for i := range listed {
		if listed[i].ID == "tmpdir" {
			listed[i].stale = []string{alias}
		}
	}
	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	i := slices.IndexFunc(o.RefusedFolders, func(f scan.Refusal) bool { return f.Path == alias })
	if i < 0 || !strings.Contains(o.RefusedFolders[i].Reason, "in use by tool") || o.Command != tmpCommand(0, "") {
		t.Errorf("outcome = %+v", o)
	}
	checkKept(t, session, map[string]bool{"tasks/out.log": true})
}

func TestTmpDirReadsTheSecondClaudeFolderByItsNameOnDisk(t *testing.T) {
	r, _, _ := tmpSetup(t)
	second := secondRoot(t, &r)
	upper := strings.ToUpper(claudeName())
	mkfile(t, filepath.Join(second, upper, "-p", sessionA, "scratchpad", "old"), "x")
	e := tmpEntryOf(t, r)
	if len(e.stale) != 0 || len(e.RefusedFolders) != 0 {
		t.Errorf("entry = %+v", e)
	}
	if note := "; found no " + claudeName() + " in " + r.tilde(second); !strings.HasSuffix(e.Note, note) {
		t.Errorf("note = %q, want it to end with %q", e.Note, note)
	}
}

func TestTmpDirGitCheckFailsClosed(t *testing.T) {
	r, tmp, project, _ := claudeSetup(t)
	session := filepath.Join(project, sessionA)
	mkfile(t, filepath.Join(session, "scratchpad", "old"), "x")
	ctx := context.Background()
	listed := r.List(ctx, nil)

	// A lookup beside a HEAD in the project folder fails.
	mkfile(t, filepath.Join(project, "HEAD"), "ref: refs/heads/main\n")
	rootLstat = func(dir *os.Root, name string) (fs.FileInfo, error) {
		if name == "objects" {
			return nil, &fs.PathError{Op: "lstat", Path: name, Err: syscall.EIO}
		}
		return dir.Lstat(name)
	}
	t.Cleanup(func() { rootLstat = (*os.Root).Lstat })

	e := tmpEntryOf(t, r)
	rel := claudeName() + "/-Users-me-Code-app/" + sessionA
	want := "cannot check " + r.tilde(project) + " for a Git repository: cannot check objects: lstat objects: input/output error"
	if got := refusedRels(t, e, tmp)[rel]; len(e.stale) != 0 || got != want {
		t.Errorf("stale = %q, refusal = %q, want %q", e.stale, got, want)
	}
	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	if got := refusedRels(t, o.Entry, tmp)[rel]; got != want {
		t.Errorf("apply refusal = %q, want %q", got, want)
	}
	checkKept(t, session, map[string]bool{"scratchpad/old": true})
}

func TestTmpDirTriesEverySpellingOfTheRoot(t *testing.T) {
	r, tmp, project, insp := claudeSetup(t)
	if !caseInsensitive(t, r.Home) {
		t.Skip("the file system is case-sensitive")
	}
	session := filepath.Join(project, sessionA)
	mkfile(t, filepath.Join(session, "scratchpad", "x"), "x")
	// $TMPDIR is a symlink in the temporary directory to itself,
	// so one spelling of the root is inside the other.
	alias := filepath.Join(tmp, "alias")
	if err := os.Symlink(".", alias); err != nil {
		t.Fatal(err)
	}
	r.TmpDir = alias
	// A process names the session through the symlink, in another case.
	named := filepath.Join(alias, strings.ToUpper(claudeName()), "-Users-me-Code-app", sessionA, "scratchpad", "x")
	insp.use(procs.UseArgs, named)
	ctx := context.Background()

	listed := r.List(ctx, nil)
	e := tmpEntryOf(t, r)
	if len(e.stale) != 0 {
		t.Errorf("stale = %q", e.stale)
	}
	rel := claudeName() + "/-Users-me-Code-app/" + sessionA
	if got := refusedRels(t, e, tmp)[rel]; !strings.Contains(got, "in use by tool (PID 42), whose command line names") {
		t.Errorf("refusal = %q", got)
	}
	for i := range listed {
		if listed[i].ID == "tmpdir" {
			listed[i].stale = []string{session}
		}
	}
	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	i := slices.IndexFunc(o.RefusedFolders, func(f scan.Refusal) bool { return f.Path == session })
	if i < 0 || !strings.Contains(o.RefusedFolders[i].Reason, "in use by tool") || o.Command != tmpCommand(0, "") {
		t.Errorf("outcome = %+v", o)
	}
	checkKept(t, session, map[string]bool{"scratchpad/x": true})
}

func TestTmpDirCountsAnUnreadableSpellingAsInUse(t *testing.T) {
	r, tmp, project, insp := claudeSetup(t)
	session := filepath.Join(project, sessionA)
	mkfile(t, filepath.Join(session, "scratchpad", "x"), "x")
	// A process names the session in another case,
	// and plonge cannot read the status of that spelling.
	upper := strings.ToUpper(claudeName())
	insp.use(procs.UseOpen, filepath.Join(tmp, upper, "-Users-me-Code-app", sessionA, "tasks", "out.log"))
	identityLstat = func(p string) (fs.FileInfo, error) {
		if strings.Contains(p, upper) {
			return nil, &fs.PathError{Op: "lstat", Path: p, Err: syscall.EIO}
		}
		return os.Lstat(p)
	}
	t.Cleanup(func() { identityLstat = os.Lstat })
	ctx := context.Background()

	listed := r.List(ctx, nil)
	e := tmpEntryOf(t, r)
	rel := claudeName() + "/-Users-me-Code-app/" + sessionA
	// The session is refused; its scratchpad entry, which no process uses,
	// is selected in its place.
	if got := refusedRels(t, e, tmp)[rel]; slices.Contains(e.stale, session) || !strings.Contains(got, "in use by tool (PID 42), which has") {
		t.Errorf("stale = %q, refusal = %q", e.stale, got)
	}
	for i := range listed {
		if listed[i].ID == "tmpdir" {
			listed[i].stale = []string{session}
		}
	}
	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	if got := refusedRels(t, o.Entry, tmp)[rel]; !strings.Contains(got, "in use by tool") || o.Command != tmpCommand(0, "") {
		t.Errorf("refusal = %q, outcome = %+v", got, o)
	}
	checkKept(t, session, map[string]bool{"scratchpad/x": true})
}

func TestTmpDirMatchesRootSpellingsOfAnotherLength(t *testing.T) {
	for name, spelling := range map[string]string{
		"same length": "SCRATCH-TMP",
		"long s":      "ſcratch-tmp",
	} {
		t.Run(name, func(t *testing.T) {
			r, _, insp := tmpSetup(t)
			root := filepath.Join(r.Home, "scratch-tmp")
			session := filepath.Join(root, claudeName(), "-p", sessionA)
			mkfile(t, filepath.Join(session, "tasks", "out.log"), "x")
			other := filepath.Join(r.Home, spelling)
			a, errA := os.Stat(root)
			b, errB := os.Stat(other)
			if errA != nil || errB != nil || !os.SameFile(a, b) {
				t.Skipf("the file system does not find %q as %q", other, root)
			}
			r.TmpDir = root
			// A process holds a file open under another spelling of the
			// temporary directory.
			insp.use(procs.UseOpen, filepath.Join(other, claudeName(), "-p", sessionA, "tasks", "out.log"))
			ctx := context.Background()

			listed := r.List(ctx, nil)
			e := tmpEntryOf(t, r)
			if slices.Contains(e.stale, session) {
				t.Errorf("stale = %q", e.stale)
			}
			rel := claudeName() + "/-p/" + sessionA
			if got := refusedRels(t, e, root)[rel]; !strings.Contains(got, "in use by tool (PID 42), which has") {
				t.Errorf("refusal = %q", got)
			}
			for i := range listed {
				if listed[i].ID == "tmpdir" {
					listed[i].stale = []string{session}
				}
			}
			o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
			if got := refusedRels(t, o.Entry, root)[rel]; !strings.Contains(got, "in use by tool") || o.Command != tmpCommand(0, "") {
				t.Errorf("refusal = %q, outcome = %+v", got, o)
			}
			checkKept(t, session, map[string]bool{"tasks/out.log": true})
		})
	}
}

func TestTmpDirApplyRefusesAClaudeFolderRenamedInCase(t *testing.T) {
	r, tmp, project, _ := claudeSetup(t)
	if !caseInsensitive(t, r.Home) {
		t.Skip("the file system is case-sensitive")
	}
	session := filepath.Join(project, sessionA)
	mkfile(t, filepath.Join(session, "scratchpad", "old"), "x")
	ctx := context.Background()
	listed := r.List(ctx, nil)
	if e := tmpEntryOf(t, r); !slices.Equal(e.stale, []string{session}) {
		t.Fatalf("stale = %q", e.stale)
	}

	// Between the listing and the deletion, claude-<uid> is renamed
	// in case only, so a fresh listing would skip it.
	upper := strings.ToUpper(claudeName())
	if err := os.Rename(filepath.Join(tmp, claudeName()), filepath.Join(tmp, upper)); err != nil {
		t.Fatal(err)
	}
	if e := tmpEntryOf(t, r); len(e.stale) != 0 {
		t.Fatalf("fresh listing stale = %q", e.stale)
	}
	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	rel := claudeName() + "/-Users-me-Code-app/" + sessionA
	want := "its folder " + claudeName() + " no longer has that exact name on disk"
	if got := refusedRels(t, o.Entry, tmp)[rel]; got != want || o.Command != tmpCommand(0, "") {
		t.Errorf("refusal = %q, want %q, outcome = %+v", got, want, o)
	}
	checkKept(t, filepath.Join(tmp, upper, "-Users-me-Code-app", sessionA), map[string]bool{"scratchpad/old": true})
}

func TestTmpDirApplyRefusesAChangedNameOnDisk(t *testing.T) {
	r, tmp, project, _ := claudeSetup(t)
	session := filepath.Join(project, sessionA)
	mkfile(t, filepath.Join(session, "scratchpad", "old"), "x")
	ctx := context.Background()
	listed := r.List(ctx, nil)

	// The folder that holds the sessions reports a name in another case.
	tmpReadNames = func(dir *os.Root) ([]string, error) {
		names, err := readNames(dir)
		for i, n := range names {
			if n == claudeName() {
				names[i] = strings.ToUpper(n)
			}
		}
		return names, err
	}
	t.Cleanup(func() { tmpReadNames = readNames })

	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	rel := claudeName() + "/-Users-me-Code-app/" + sessionA
	want := "its folder " + claudeName() + " no longer has that exact name on disk"
	if got := refusedRels(t, o.Entry, tmp)[rel]; got != want || o.Command != tmpCommand(0, "") {
		t.Errorf("refusal = %q, want %q, outcome = %+v", got, want, o)
	}
	checkKept(t, session, map[string]bool{"scratchpad/old": true})
}

// TestTmpDirKeepsASessionBelowAnUndecodedFolder checks that a process
// that uses a path whose name lsof could not decode, below a folder
// that is an ancestor of a session folder in another case,
// keeps the session at every depth of the folder above the session,
// and that a folder whose identity cannot be read keeps it
// when its names match the session's without case.
func TestTmpDirKeepsASessionBelowAnUndecodedFolder(t *testing.T) {
	checkSessionBelowUndecodedFolder(t, "t", func(t *testing.T, r *Runner, tmp string) string {
		real, err := filepath.EvalSymlinks(tmp)
		if err != nil {
			t.Fatal(err)
		}
		return real
	})
}

// TestTmpDirKeepsASessionBelowAnUndecodedFolderInTheSecondRoot checks the
// same in Claude Code's directory, the second directory that the rule reads.
func TestTmpDirKeepsASessionBelowAnUndecodedFolderInTheSecondRoot(t *testing.T) {
	checkSessionBelowUndecodedFolder(t, "PRIVATE-TMP", func(t *testing.T, r *Runner, _ string) string {
		return secondRoot(t, r)
	})
}

// aboveInAnotherCase returns the folder two levels above tmp,
// whose name is that of the test, in upper case.
func aboveInAnotherCase(tmp string) string {
	above := filepath.Dir(filepath.Dir(tmp))
	return filepath.Join(filepath.Dir(above), strings.ToUpper(filepath.Base(above)))
}

// checkSessionBelowUndecodedFolder runs the cases of
// TestTmpDirKeepsASessionBelowAnUndecodedFolder in the directory
// that root returns, with its path resolved.
// spelled is that directory's name in another case.
func checkSessionBelowUndecodedFolder(t *testing.T, spelled string, root func(t *testing.T, r *Runner, tmp string) string) {
	t.Helper()
	upper := strings.ToUpper(claudeName())
	for _, tc := range []struct {
		name   string
		folder func(tmp string) string
		fail   bool
		kept   bool
	}{
		{"claude folder", func(tmp string) string { return filepath.Join(tmp, upper) }, false, true},
		{"project folder", func(tmp string) string { return filepath.Join(tmp, upper, "-P^A") }, false, true},
		{"root", func(tmp string) string { return filepath.Join(filepath.Dir(tmp), spelled) }, false, true},
		{"unreadable folder", func(tmp string) string { return filepath.Join(tmp, upper) }, true, true},
		{"another project", func(tmp string) string { return filepath.Join(tmp, upper, "-other") }, false, false},
		// The folder named after the test, which holds the directory.
		{"folder above the root", aboveInAnotherCase, false, true},
		{"unreadable folder above the root", aboveInAnotherCase, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, tmp, insp := tmpSetup(t)
			tmp = root(t, &r, tmp)
			// The project folder's name holds the two characters ^A,
			// which lsof prints as it prints the byte 0x01.
			session := filepath.Join(tmp, claudeName(), "-p^A", sessionA)
			mkfile(t, filepath.Join(session, "tasks", "out.log"), "x")
			folder := tc.folder(tmp)
			insp.use(procs.UseUnder, folder)
			if tc.fail {
				identityStat = func(p string) (fs.FileInfo, error) {
					if p == folder {
						return nil, &fs.PathError{Op: "stat", Path: p, Err: syscall.EIO}
					}
					return os.Stat(p)
				}
				t.Cleanup(func() { identityStat = os.Stat })
			}
			ctx := context.Background()

			listed := r.List(ctx, nil)
			e := tmpEntryOf(t, r)
			rel := claudeName() + "/-p^A/" + sessionA
			got := refusedRels(t, e, tmp)[rel]
			if !tc.kept {
				if !slices.Contains(e.stale, session) || got != "" {
					t.Fatalf("stale = %q, refusal = %q", e.stale, got)
				}
				return
			}
			want := "in use by tool (PID 42), which uses a path in " + folder + " whose name lsof could not decode"
			if slices.Contains(e.stale, session) || got != want {
				t.Errorf("stale = %q, refusal = %q, want %q", e.stale, got, want)
			}
			for i := range listed {
				if listed[i].ID == "tmpdir" {
					listed[i].stale = []string{session}
				}
			}
			o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
			if got := refusedRels(t, o.Entry, tmp)[rel]; got != want {
				t.Errorf("refusal when it applies = %q, outcome = %+v", got, o)
			}
			checkKept(t, session, map[string]bool{"tasks/out.log": true})
		})
	}
}

func TestTmpDirNamesTheRightLocationWhenTmpDirIsInsideTheSecondRoot(t *testing.T) {
	r, _, _ := tmpSetup(t)
	// Claude Code's directory holds $TMPDIR, as /tmp holds /tmp/user/<uid>
	// when libpam-tmpdir sets TMPDIR.
	second := filepath.Join(r.Home, "s-tmp")
	main := filepath.Join(second, "user", "T")
	if err := os.MkdirAll(main, 0o700); err != nil {
		t.Fatal(err)
	}
	mkfile(t, filepath.Join(main, "old-file"), "x")
	r.TmpDir, r.ClaudeTmpDir, r.ClaudeTmpTarget = main, second, ""
	ctx := context.Background()
	inSecond := "the temporary directory and in " + r.tilde(filepath.Join(second, claudeName()))

	// Only an entry of $TMPDIR is selected.
	listed := r.List(ctx, nil)
	if e := tmpEntryOf(t, r); !slices.Equal(e.stale, []string{filepath.Join(main, "old-file")}) || e.Command != tmpCommand(1, "") {
		t.Errorf("stale = %q, command = %q", e.stale, e.Command)
	}
	if o := tmpOutcome(t, r.Clean(ctx, listed, Options{})); o.Command != tmpCommand(1, "") {
		t.Errorf("dry-run command = %q", o.Command)
	}

	// A stale session in Claude Code's directory is selected as well.
	session := filepath.Join(second, claudeName(), "-p", sessionA)
	mkfile(t, filepath.Join(session, "scratchpad", "old"), "x")
	listed = r.List(ctx, nil)
	e := tmpEntryOf(t, r)
	if want := []string{filepath.Join(main, "old-file"), session}; !slices.Equal(e.stale, want) || e.Command != tmpCommand(2, inSecond) {
		t.Errorf("stale = %q, command = %q", e.stale, e.Command)
	}
	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	if o.Status != Ran || o.Command != tmpCommand(2, inSecond) {
		t.Errorf("outcome = %+v", o)
	}
	checkKept(t, second, map[string]bool{"user/T/old-file": false, claudeName() + "/-p/" + sessionA: false})
}

// TestTmpDirKeepsEntriesBelowAnUndecodedFolderThroughASymlinkRoot checks,
// for each directory that the rule reads, that a process that uses a path
// whose name lsof could not decode, below a symlink that names the
// directory, spelled in another case, keeps the entries of the directory.
func TestTmpDirKeepsEntriesBelowAnUndecodedFolderThroughASymlinkRoot(t *testing.T) {
	for _, second := range []bool{false, true} {
		t.Run(map[bool]string{false: "temporary directory", true: "second directory"}[second], func(t *testing.T) {
			r, tmp, insp := tmpSetup(t)
			if !caseInsensitive(t, r.Home) {
				t.Skip("the file system is case-sensitive")
			}
			var dir, entry, rel string
			if second {
				dir = secondRoot(t, &r)
				rel = claudeName() + "/-p^A/" + sessionA
			} else {
				var err error
				if dir, err = filepath.EvalSymlinks(tmp); err != nil {
					t.Fatal(err)
				}
				r.TmpDir = filepath.Join(r.Home, "tmp-link")
				if err := os.Symlink(dir, r.TmpDir); err != nil {
					t.Fatal(err)
				}
				rel = "old^A"
			}
			entry = filepath.Join(dir, filepath.FromSlash(rel))
			mkfile(t, filepath.Join(entry, "file"), "x")
			// lsof prints the path through the symlink, in upper case.
			folder := filepath.Join(r.Home, "TMP-LINK")
			insp.use(procs.UseUnder, folder)
			ctx := context.Background()

			listed := r.List(ctx, nil)
			e := tmpEntryOf(t, r)
			want := "in use by tool (PID 42), which uses a path in " + folder + " whose name lsof could not decode"
			if got := refusedRels(t, e, dir)[rel]; slices.Contains(e.stale, entry) || got != want {
				t.Errorf("stale = %q, refusal = %q, want %q", e.stale, got, want)
			}
			for i := range listed {
				if listed[i].ID == "tmpdir" {
					listed[i].stale = []string{entry}
				}
			}
			o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
			if got := refusedRels(t, o.Entry, dir)[rel]; got != want {
				t.Errorf("refusal when it applies = %q, outcome = %+v", got, o)
			}
			checkKept(t, entry, map[string]bool{"file": true})
		})
	}
}
