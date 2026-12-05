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
	if o.Status != Ran || o.Command != tmpCommand(2) {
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
	if o.Status != Ran || o.Command != tmpCommand(2) {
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
	if o.Status != Ran || o.Command != tmpCommand(1) {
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
		if o.Command != tmpCommand(0) {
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
			if o.Command != tmpCommand(0) || len(o.RefusedFolders) != 2 {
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
	if o.Command != tmpCommand(0) || len(o.RefusedFolders) != 2 {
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
			if o.Command != tmpCommand(0) {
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
	if o.Command != tmpCommand(0) || o.Bytes != 0 {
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
	if o.Command != tmpCommand(0) || len(o.RefusedFolders) != 2 {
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
	if got := refusedRels(t, o.Entry, tmp); !maps.Equal(got, want) || o.Command != tmpCommand(0) {
		t.Errorf("refused = %q, want %q, outcome = %+v", got, want, o)
	}
	checkKept(t, session, map[string]bool{"scratchpad/old": true})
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

func TestTmpDirMatchesAnOpenFileByIdentity(t *testing.T) {
	r, tmp, project, insp := claudeSetup(t)
	if !caseInsensitive(t, r.Home) {
		t.Skip("the file system is case-sensitive")
	}
	session := filepath.Join(project, sessionA)
	mkfile(t, filepath.Join(session, "tasks", "out.log"), "x")
	// $TMPDIR spells the temporary directory in another case than on disk,
	// and a process holds a file open under the spelling on disk.
	r.TmpDir = filepath.Join(filepath.Dir(tmp), strings.ToLower(filepath.Base(tmp)))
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
	alias := filepath.Join(r.TmpDir, claudeName(), "-Users-me-Code-app", sessionA)
	for i := range listed {
		if listed[i].ID == "tmpdir" {
			listed[i].stale = []string{alias}
		}
	}
	o := tmpOutcome(t, r.Clean(ctx, listed, Options{Apply: true}))
	i := slices.IndexFunc(o.RefusedFolders, func(f scan.Refusal) bool { return f.Path == alias })
	if i < 0 || !strings.Contains(o.RefusedFolders[i].Reason, "in use by tool") || o.Command != tmpCommand(0) {
		t.Errorf("outcome = %+v", o)
	}
	checkKept(t, session, map[string]bool{"tasks/out.log": true})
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
	if i < 0 || !strings.Contains(o.RefusedFolders[i].Reason, "in use by tool") || o.Command != tmpCommand(0) {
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
	if got := refusedRels(t, o.Entry, tmp)[rel]; !strings.Contains(got, "in use by tool") || o.Command != tmpCommand(0) {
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
			if got := refusedRels(t, o.Entry, root)[rel]; !strings.Contains(got, "in use by tool") || o.Command != tmpCommand(0) {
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
	if got := refusedRels(t, o.Entry, tmp)[rel]; got != want || o.Command != tmpCommand(0) {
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
	if got := refusedRels(t, o.Entry, tmp)[rel]; got != want || o.Command != tmpCommand(0) {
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
	upper := strings.ToUpper(claudeName())
	for _, tc := range []struct {
		name   string
		folder func(tmp string) string
		fail   bool
		kept   bool
	}{
		{"claude folder", func(tmp string) string { return filepath.Join(tmp, upper) }, false, true},
		{"project folder", func(tmp string) string { return filepath.Join(tmp, upper, "-P^A") }, false, true},
		{"root", func(tmp string) string { return filepath.Join(filepath.Dir(tmp), "t") }, false, true},
		{"unreadable folder", func(tmp string) string { return filepath.Join(tmp, upper) }, true, true},
		{"another project", func(tmp string) string { return filepath.Join(tmp, upper, "-other") }, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, tmp, insp := tmpSetup(t)
			tmp, err := filepath.EvalSymlinks(tmp)
			if err != nil {
				t.Fatal(err)
			}
			// The project folder's name holds the two characters ^A,
			// which lsof prints as it prints the byte 0x01.
			session := filepath.Join(tmp, claudeName(), "-p^A", sessionA)
			mkfile(t, filepath.Join(session, "tasks", "out.log"), "x")
			folder := tc.folder(tmp)
			insp.use(procs.UseUnder, folder)
			if tc.fail {
				identityLstat = func(p string) (fs.FileInfo, error) {
					if p == folder {
						return nil, &fs.PathError{Op: "lstat", Path: p, Err: syscall.EIO}
					}
					return os.Lstat(p)
				}
				t.Cleanup(func() { identityLstat = os.Lstat })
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
