package global

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mattt/plonge/internal/clean"
	"github.com/mattt/plonge/internal/procs"
	"github.com/mattt/plonge/internal/rules"
	"github.com/mattt/plonge/internal/scan"
)

// The temporary directory has no cleanup command, so this rule is built in.
// It selects the entries directly in the directory that $TMPDIR names,
// or /tmp when TMPDIR is not set, after it resolves symlinks.
// In the current user's claude-<uid> folder, it selects Claude Code's
// session folders, or the entries in their scratchpads, as tmpclaude.go describes.
// An entry is stale when it and everything in it last changed,
// by modification time or status change time, at least TmpAge ago.
// The rule keeps the names in tmpManagedNames without looking at them,
// and, on macOS, an entry with the system flag SF_NOUNLINK.
// It refuses a stale entry that is a symlink,
// is or holds a file with SF_NOUNLINK,
// is or holds a file of another user, or a file whose owner it cannot read,
// is or holds a mount point, by its device or the mount table,
// is used by a running process, as the shared process inspector reports,
// is or holds a socket, a named pipe, or a device,
// holds an entry that changed more recently,
// or is or holds a Git repository, and reports it in RefusedFolders.

// tmpManagedNames are patterns, in the syntax of filepath.Match,
// for entries that the operating system creates and manages.
var tmpManagedNames = []string{
	// macOS frameworks, launchd, XPC services, and app sandboxes
	// keep per-process data in directories named for their bundle IDs.
	"com.apple.*",
	// Foundation stages documents that apps are saving here.
	"TemporaryItems",
	// Contacts keeps its lock files here.
	".AddressBookLocks",
	// macOS stages cryptex personalization data here.
	"cryptex*",
	// X11 and the session manager listen on sockets in these directories,
	// which systemd-tmpfiles creates at boot.
	".X11-unix", ".ICE-unix", ".XIM-unix", ".font-unix", ".Test-unix",
	// The X server locks its display number with these files.
	".X*-lock",
	// systemd gives each service with PrivateTmp= its own directory here.
	"systemd-private-*",
	// snapd keeps the private temporary directories of snaps here.
	"snap-private-tmp",
}

// tmpManaged reports whether name is in tmpManagedNames.
func tmpManaged(name string) bool {
	return slices.ContainsFunc(tmpManagedNames, func(pattern string) bool {
		ok, _ := filepath.Match(pattern, name)
		return ok
	})
}

// DefaultTmpAge is how long ago an entry must have last changed
// when the rules give no tmpdir_age_hours.
const DefaultTmpAge = 24 * time.Hour

// tmpCommand is the Command of the tmpdir rule when it deletes n entries
// in where, as tmpWhere names it, or in the temporary directory
// when where is "".
func tmpCommand(n int, where string) string {
	if where == "" {
		where = "the temporary directory"
	}
	return fmt.Sprintf("delete %d stale entries in %s (built in)", n, where)
}

// tmpDiskUsage measures an entry before and after its deletion.
// A test replaces it to change the entry's folders while plonge measures.
var tmpDiskUsage = scan.DiskUsage

// tmpWhere names, for tmpCommand, the locations of the entries in stale:
// "" when none is in the second root in roots,
// and otherwise its claude-<uid> folder,
// after the temporary directory when an entry is there too.
// It finds each entry's root with tmpRootOf, as the deletion does,
// because one root can be inside the other, as when $TMPDIR is
// /tmp/user/<uid> and Claude Code's directory is /tmp.
func (r Runner) tmpWhere(roots []*tmpRoot, stale []string) string {
	if len(roots) < 2 {
		return ""
	}
	inMain, inSecond := false, false
	for _, p := range stale {
		if root, _ := tmpRootOf(roots, p); root == roots[1] {
			inSecond = true
		} else {
			inMain = true
		}
	}
	if !inSecond {
		return ""
	}
	name := r.tilde(filepath.Join(roots[1].path, claudeName()))
	if inMain {
		return "the temporary directory and in " + name
	}
	return name
}

// tmpEntry returns the rule for stale entries in the temporary directory,
// or false when it does not apply on this machine.
func (r Runner) tmpEntry(ctx context.Context) (Entry, bool) {
	if r.TmpDir == "" || (r.GOOS != "darwin" && r.GOOS != "linux") {
		return Entry{}, false
	}
	e := Entry{ID: rules.TmpDirRuleID, Tool: "lsof", Kind: rules.KindPrune, Path: r.TmpDir, stale: []string{}}
	main, reason := r.tmpState(ctx)
	if reason != "" {
		e.Skipped = reason
		return e, true
	}
	defer main.Close()
	e.Path = main.path
	// Find both roots before selecting entries,
	// so that no entry of one holds the other.
	roots, note := r.tmpRoots(ctx, main)
	if len(roots) > 1 {
		defer roots[1].Close()
	}
	cutoff := r.clock().Add(-r.TmpAge)
	var refused []tmpRefusal
	candidates, recent, managed, err := r.tmpCandidates(main, cutoff, &refused)
	if err != nil {
		e.Skipped = "cannot read the temporary directory: " + err.Error()
		return e, true
	}
	all := [][]tmpCandidate{candidates}
	var notes []string
	if len(roots) > 1 {
		sessions, n, read := r.claudeCandidates(roots[1], cutoff, &refused)
		recent += n
		all = append(all, sessions)
		note = read
	}
	if note != "" {
		notes = append(notes, note)
	}
	for _, f := range refused {
		e.refuseFolder(f.path, f.reason)
	}
	snap, err := r.processes().Snapshot(ctx)
	if err != nil {
		e.Skipped = "cannot list processes: " + err.Error()
		return e, true
	}
	// selectStale checks each entry in cs, in root, that is not recent,
	// adds the ones that pass to the entry, and returns the others.
	selectStale := func(root *tmpRoot, cs []tmpCandidate) (failed []tmpCandidate) {
		var checked []tmpCandidate
		for _, c := range cs {
			if c.recent {
				failed = append(failed, c)
				continue
			}
			ids := map[string]fileID{}
			chain, reason, gone := r.tmpCheckEntry(root, c.rel, cutoff, ids)
			if gone {
				continue
			}
			if chain != nil {
				chain.Close()
			}
			// Compare the checked entry, not its path, with the other
			// locations and with what processes use, so that an alias
			// such as a case change on a case-insensitive file system
			// cannot pass.
			if reason == "" {
				reason = r.reservedRefusal(root, ids[""])
			}
			if reason == "" {
				reason = r.inUse(snap, root, c.rel, c.path, ids[""])
			}
			if reason != "" {
				e.refuseFolder(c.path, reason)
				failed = append(failed, c)
				continue
			}
			checked = append(checked, c)
		}
		paths := make([]string, len(checked))
		guard := make([]bool, len(checked))
		for i, c := range checked {
			paths[i], guard[i] = c.path, true
		}
		sizes, reasons := scan.GuardedSizes(paths, guard, nil)
		for i, c := range checked {
			if reasons[i] != "" {
				e.refuseFolder(c.path, reasons[i])
				failed = append(failed, c)
				continue
			}
			e.stale = append(e.stale, c.path)
			e.Bytes += sizes[i]
		}
		return failed
	}
	for i, root := range roots {
		// A session folder that does not pass gives way to the stale entries
		// in its scratchpad.
		var scratch []tmpCandidate
		for _, c := range selectStale(root, all[i]) {
			if !c.session {
				continue
			}
			found, n, err := r.scratchEntries(root, c.rel, cutoff)
			if err != nil {
				e.refuseFolder(filepath.Join(c.path, claudeScratchpad), err.Error())
			}
			scratch = append(scratch, found...)
			recent += n
		}
		selectStale(root, scratch)
	}
	e.Command = tmpCommand(len(e.stale), r.tmpWhere(roots, e.stale))
	e.Note = strings.Join(append([]string{fmt.Sprintf("kept without checks: %d changed in the last %s, %d managed by the system",
		recent, ageText(r.TmpAge), managed)}, notes...), "; ")
	return e, true
}

// tmpCandidates returns the entries in the temporary directory, main,
// that the rule checks, and counts the recent entries, which changed
// in the period, and the system-managed entries, which it keeps
// without checks. It never selects a claude-<uid> folder of any user
// as a whole, and adds the current user's to refused when it cannot
// read it. It leaves other users' claude-<n> folders alone without
// counting them.
func (r Runner) tmpCandidates(main *tmpRoot, cutoff time.Time, refused *[]tmpRefusal) (candidates []tmpCandidate, recent, managed int, err error) {
	names, err := readNames(main.root)
	if err != nil {
		return nil, 0, 0, err
	}
	for _, name := range names {
		path := filepath.Join(main.path, name)
		if tmpManaged(name) {
			managed++
			continue
		}
		if name == claudeName() && main.noClaude != "" {
			*refused = append(*refused, tmpRefusal{path, main.noClaude})
			continue
		}
		if name == claudeName() {
			sessions, n, err := r.claudeSessions(main, name, cutoff, refused)
			if err != nil {
				*refused = append(*refused, tmpRefusal{path, err.Error()})
			}
			candidates = append(candidates, sessions...)
			recent += n
			continue
		}
		// Another user's Claude Code folder is that user's to clean,
		// and on a case-insensitive file system a name such as CLAUDE-501
		// names the current user's.
		if claudeFolder.MatchString(name) {
			continue
		}
		info, err := main.root.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		// An entry whose status cannot be read stays a candidate,
		// so that the report lists it with the reason.
		if err == nil {
			if st, ok := r.stat(info); ok {
				// macOS refuses to remove an entry with SF_NOUNLINK,
				// such as a folder that it creates for one of its services,
				// whatever its name.
				if st.noUnlink {
					managed++
					continue
				}
				if lastChange(info, st).After(cutoff) {
					recent++
					continue
				}
			}
		}
		candidates = append(candidates, tmpCandidate{rel: name, path: path})
	}
	return candidates, recent, managed, nil
}

// tmpState resolves and opens the temporary directory,
// and checks that plonge may delete entries in it.
// It returns a reason when the rule cannot run;
// otherwise the caller must close the result.
func (r Runner) tmpState(ctx context.Context) (*tmpRoot, string) {
	if !filepath.IsAbs(r.TmpDir) {
		return nil, fmt.Sprintf("the temporary directory %q is not an absolute path", r.TmpDir)
	}
	dir, err := filepath.EvalSymlinks(r.TmpDir)
	if err != nil {
		return nil, "cannot resolve the temporary directory: " + err.Error()
	}
	t, mounts, reason := r.openRoot(ctx, dir, "temporary directory")
	if reason != "" {
		return nil, reason
	}
	return &tmpRoot{tmpDir: t, mounts: mounts, aliases: []string{filepath.Clean(r.TmpDir)}, name: "temporary directory"}, ""
}

// openRoot opens dir, a resolved path, checks that plonge may delete
// entries in it, and returns the mount points in it.
// label names dir in a reason.
// It returns a reason when the rule cannot use dir;
// otherwise the caller must close the directory.
func (r Runner) openRoot(ctx context.Context, dir, label string) (t *tmpDir, mounts map[string]bool, reason string) {
	// Open the directory before the checks, and make sure afterward
	// that its path still names it, so the checks apply to what is open.
	t, err := openTmpDir(dir)
	if err != nil {
		return nil, nil, "cannot open the " + label + ": " + err.Error()
	}
	reason = r.refuseDelete(ctx, dir)
	if reason != "" {
		reason = label + " " + r.tilde(dir) + ": " + reason
	} else if !t.unchanged() {
		reason = "the " + label + " changed while plonge checked it"
	}
	if reason == "" {
		// Without the mount table, plonge cannot tell whether an entry
		// holds a mount point on the same device, so the rule cannot run.
		if mounts, err = r.mountsUnder(dir); err != nil {
			reason = "cannot list mount points: " + err.Error()
		}
	}
	if reason != "" {
		t.Close()
		return nil, nil, reason
	}
	return t, mounts, ""
}

// processes returns the inspector that the tmpdir rule asks
// which processes use an entry: the one that a test sets, or procs.System.
func (r Runner) processes() procs.Inspector {
	if r.inspector != nil {
		return r.inspector
	}
	return procs.System()
}

// tmpPathRefusal returns why plonge must not delete the checked entry
// at path, whose identity is want, in root through the folders in chain:
// Claude Code's directory is no longer the one that the rule found
// when it opened main, the entry is or holds another location
// that the rule keeps apart from root,
// a folder in chain is in a Git repository or is a Git directory,
// path no longer names the entry, or rel, the entry's slash-separated
// path in root, no longer names it by exact names on disk.
// It returns "" when plonge may.
func (r Runner) tmpPathRefusal(main, root *tmpRoot, chain *tmpChain, rel, path string, want fileID) string {
	if reason := r.claudeMoved(main); reason != "" {
		return reason
	}
	if reason := r.reservedRefusal(root, want); reason != "" {
		return reason
	}
	if reason := chain.gitRefusal(r); reason != "" {
		return reason
	}
	if !root.unchanged() {
		return "the " + root.name + " " + errReplaced.Error()
	}
	if !chain.unchanged() {
		return "a folder that holds it " + errReplaced.Error()
	}
	if reason := chain.namesRefusal(rel); reason != "" {
		return reason
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "cannot read: " + err.Error()
	}
	if id, ok := identity(info); !ok || id != want {
		return errReplaced.Error()
	}
	return ""
}

// recordedInspector remembers the error of the last snapshot it took,
// so that the tmpdir rule can stop when the processes cannot be listed.
type recordedInspector struct {
	procs.Inspector
	err error
}

func (i *recordedInspector) Snapshot(ctx context.Context) (*procs.Snapshot, error) {
	snap, err := i.Inspector.Snapshot(ctx)
	i.err = err
	return snap, err
}

// tmpInfoRefusal returns why the file that info describes keeps
// a stale entry from deletion, or "" when it does not.
// rel is the file's path in the stale entry, or "" for the entry itself.
func (r Runner) tmpInfoRefusal(info fs.FileInfo, rel string, pol tmpPolicy) string {
	is := "is"
	if rel != "" {
		is = "holds " + rel + ", which is"
	}
	if kind := specialKind(info.Mode().Type()); kind != "" {
		return is + " " + kind
	}
	st, ok := r.stat(info)
	if !ok {
		if rel == "" {
			return "cannot read its status"
		}
		return "cannot read the status of " + rel
	}
	if st.uid != pol.uid {
		if rel == "" {
			return "belongs to another user"
		}
		return "holds " + rel + ", which belongs to another user"
	}
	// A different device inside the entry is a mount point,
	// and removal would delete files on the mounted file system.
	if st.id.dev != pol.dev {
		return is + " on another file system"
	}
	if st.noUnlink {
		return is + " protected by macOS (sunlnk)"
	}
	if lastChange(info, st).After(pol.cutoff) {
		if rel == "" {
			return "changed in the last " + ageText(r.TmpAge)
		}
		return "holds " + rel + ", which changed in the last " + ageText(r.TmpAge)
	}
	return ""
}

// specialKind names a file type that a running program may still use
// without holding it open: a socket, a named pipe, or a device.
func specialKind(t fs.FileMode) string {
	switch {
	case t&fs.ModeSocket != 0:
		return "a socket"
	case t&fs.ModeNamedPipe != 0:
		return "a named pipe"
	case t&fs.ModeDevice != 0:
		return "a device"
	case t&fs.ModeIrregular != 0:
		return "a file of unknown type"
	}
	return ""
}

// lastChange returns the later of the modification time of info
// and the status change time in st. The status change time catches files
// that keep an old modification time, such as files extracted from an archive.
func lastChange(info fs.FileInfo, st fileStat) time.Time {
	if info.ModTime().After(st.changed) {
		return info.ModTime()
	}
	return st.changed
}

// ageText formats a period for the report, such as "24 hours".
func ageText(d time.Duration) string {
	return strconv.FormatFloat(d.Hours(), 'f', -1, 64) + " hours"
}

// clock returns the current time, or the time that a test sets.
func (r Runner) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// applyTmp checks the temporary directory and each listed entry again
// and deletes the entries that still pass.
// An entry that no longer passes is refused and kept,
// and the other entries are still deleted.
// The outcome's size, action, and entries are rebuilt from the entries
// that pass this final check, and its size is what they held right before.
func (r Runner) applyTmp(ctx context.Context, o *Outcome) {
	// The outcome shares its slices with the listed entry; do not write to them.
	o.RefusedFolders = slices.Clone(o.RefusedFolders)
	listed := o.stale
	o.stale, o.Bytes = []string{}, 0
	o.Command = tmpCommand(0, "")
	main, reason := r.tmpState(ctx)
	if reason == "" {
		defer main.Close()
		if main.path != o.Path {
			reason = "the temporary directory is now " + r.tilde(main.path)
		}
	}
	if reason != "" {
		o.Status, o.Reason = Skipped, reason
		return
	}
	roots, _ := r.tmpRoots(ctx, main)
	if len(roots) > 1 {
		defer roots[1].Close()
	}
	cutoff := r.clock().Add(-r.TmpAge)
	insp := &recordedInspector{Inspector: r.processes()}
	// snapshot lists the processes again when the last list is older
	// than clean.SnapshotAge, as clean.InUseChecker does.
	var snap *procs.Snapshot
	var taken time.Time
	snapshot := func() (*procs.Snapshot, error) {
		if t := time.Now(); taken.IsZero() || t.Sub(taken) > clean.SnapshotAge {
			snap, _ = insp.Snapshot(ctx)
			taken = t
		}
		return snap, insp.err
	}
	var failures []string
	for _, path := range listed {
		root, rel := tmpRootOf(roots, path)
		if root == nil {
			o.refuseFolder(path, "is not an entry that the rule selects")
			continue
		}
		ids := map[string]fileID{}
		chain, reason, gone := r.tmpCheckEntry(root, rel, cutoff, ids)
		if gone {
			continue
		}
		if reason == "" {
			reason = scan.GitRefusal(path)
		}
		if reason == "" {
			s, err := snapshot()
			if err != nil {
				// A failed list does not show that no process uses an entry,
				// so the rule stops here, as it would when it lists.
				failures = append(failures, "stopped: cannot list processes: "+err.Error())
				chain.Close()
				break
			}
			reason = r.inUse(s, root, rel, path, ids[""])
		}
		// The Git, process, and size checks read the entry by its path,
		// so make sure, before and after the size check, that the path
		// still names the checked entry, through the folders that hold it.
		if reason == "" {
			reason = r.tmpPathRefusal(main, root, chain, rel, path, ids[""])
		}
		var before int64
		if reason == "" {
			before = tmpDiskUsage(path)
			reason = r.tmpPathRefusal(main, root, chain, rel, path, ids[""])
		}
		if reason != "" {
			if chain != nil {
				chain.Close()
			}
			o.refuseFolder(path, reason)
			continue
		}
		o.stale = append(o.stale, path)
		o.Bytes += before
		if err := tmpRemove(chain.dir(), chain.path(), filepath.Base(path), "", ids); err != nil {
			failures = append(failures, path+": "+err.Error())
		}
		chain.Close()
		o.FreedBytes += max(0, before-tmpDiskUsage(path))
	}
	o.Command = tmpCommand(len(o.stale), r.tmpWhere(roots, o.stale))
	if insp.err != nil && len(o.stale) == 0 {
		o.Status, o.Reason = Skipped, "cannot list processes: "+insp.err.Error()
		return
	}
	if len(failures) > 0 {
		o.Status, o.Reason = Failed, strings.Join(failures, "; ")
		return
	}
	o.Status = Ran
}
