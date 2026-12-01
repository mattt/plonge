// Package clean deletes the cache directories that a scan found.
package clean

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/mattt/plonge/internal/disk"
	"github.com/mattt/plonge/internal/procs"
	"github.com/mattt/plonge/internal/scan"
)

// The statuses of an Item.
const (
	WouldDelete = "would delete"
	Deleted     = "deleted"
	Skipped     = "skipped"
	Failed      = "failed"
)

// Options select the caches to delete.
type Options struct {
	Apply         bool // delete; without it, only report
	IncludeActive bool // also take caches in roots that are not quiet
	MinSize       int64
	QuietHours    float64
	Now           time.Time
	// StillBusy, when set, asks again whether an agent might work in a root.
	// It returns why the root is busy, or "" when it is not.
	// Run calls it once per root, before the first deletion there.
	StillBusy func(root string) string
	// InUse, when set, asks whether a running process uses a cache
	// through any of its paths, as scan.Candidate.Paths gives them.
	// It returns why the cache is in use, or "" when it is not.
	// Run calls it before it checks and deletes each cache.
	InUse func(paths []string) string
	// ProtectPatterns, when set, reads the protect patterns again.
	// Run calls it for each cache after the other checks before deletion,
	// as scan.VerifyWith describes, and skips the cache when it fails.
	// Without it, Verify applies the patterns of the scan.
	ProtectPatterns func() ([]string, error)
}

// Item is one selected cache and what happened to it.
type Item struct {
	Path       string `json:"path"`
	Project    string `json:"project"`
	Rule       string `json:"rule"`
	Bytes      int64  `json:"bytes"`
	Status     string `json:"status"`
	Reason     string `json:"reason,omitempty"`
	FreedBytes int64  `json:"freed_bytes"`
}

// Group counts caches and their size.
type Group struct {
	Caches int   `json:"caches"`
	Bytes  int64 `json:"bytes"`
}

func (g *Group) add(n int64) {
	g.Caches++
	g.Bytes += n
}

// NotSelected counts the caches that the options left out.
type NotSelected struct {
	Busy      Group `json:"busy"`
	Active    Group `json:"active"`
	BelowSize Group `json:"below_size"`
}

// Result is the outcome of a clean.
type Result struct {
	Applied     bool        `json:"applied"`
	Items       []Item      `json:"items"`
	Selected    Group       `json:"selected"`
	NotSelected NotSelected `json:"not_selected"`
	FreedBytes  int64       `json:"freed_bytes"`
	Skipped     int         `json:"skipped"`
	Failed      int         `json:"failed"`
	Errors      []string    `json:"errors"`
	// Roots counts the roots, including the ones in SkippedRoots,
	// which plonge did not scan.
	Roots        int                `json:"roots"`
	SkippedRoots []scan.SkippedRoot `json:"skipped_roots"`
	// Protected lists the protected checkouts whose caches the scan kept;
	// those caches are not in Items, the totals, or Refused.
	Protected []scan.Protection `json:"protected"`
	// Spellings map the roots that were given through a symlink
	// to the physical paths that the result shows.
	Spellings []scan.Spelling `json:"spellings"`
	// Refused lists the caches that the scan refused
	// because a running process uses them, or they are or hold a Git repository.
	Refused []scan.Refusal `json:"refused"`

	ActivitySources []scan.Source `json:"activity_sources"`
	// HomeVolume is the free space on the home directory's volume
	// before and after the deletions; it is nil without Apply.
	HomeVolume *disk.Change `json:"home_volume,omitempty"`
}

type planned struct {
	item Item
	root string
	cand scan.Candidate
}

// Run selects caches from the scan results and, with Apply, deletes them.
// sizes holds one slice per root, in the order of the candidates.
func Run(ctx context.Context, roots []scan.Root, sizes [][]int64, opts Options) Result {
	res := Result{Applied: opts.Apply, Items: []Item{}, Errors: []string{}, Refused: []scan.Refusal{}, ActivitySources: []scan.Source{},
		Roots: len(roots), SkippedRoots: []scan.SkippedRoot{}, Protected: []scan.Protection{}, Spellings: []scan.Spelling{}}
	var plan []planned
	for i, root := range roots {
		res.Spellings = append(res.Spellings, root.Spellings...)
		if root.Skipped != "" {
			res.SkippedRoots = append(res.SkippedRoots, scan.SkippedRoot{Path: root.Path, Reason: root.Skipped})
			continue
		}
		res.Errors = append(res.Errors, root.Errors...)
		res.Protected = scan.AddProtected(res.Protected, root.Protected...)
		res.Refused = append(res.Refused, root.Refused...)
		quiet := scan.Quiet(root.LastActivity, opts.Now, opts.QuietHours)
		for j, c := range root.Candidates {
			n := sizes[i][j]
			switch {
			case root.Busy:
				res.NotSelected.Busy.add(n)
				continue
			case !quiet && !opts.IncludeActive:
				res.NotSelected.Active.add(n)
				continue
			case n < opts.MinSize:
				res.NotSelected.BelowSize.add(n)
				continue
			}
			res.Selected.add(n)
			plan = append(plan, planned{
				item: Item{Path: c.Path, Project: root.Path, Rule: c.Rule, Bytes: n, Status: WouldDelete},
				root: root.Path,
				cand: c,
			})
		}
	}
	sort.SliceStable(plan, func(a, b int) bool {
		if plan[a].item.Bytes != plan[b].item.Bytes {
			return plan[a].item.Bytes > plan[b].item.Bytes
		}
		return plan[a].item.Path < plan[b].item.Path
	})
	busy := map[string]string{}
	for _, p := range plan {
		if opts.Apply {
			if opts.StillBusy != nil {
				if _, asked := busy[p.root]; !asked {
					busy[p.root] = opts.StillBusy(p.root)
				}
			}
			if reason := busy[p.root]; reason != "" {
				p.item.Status, p.item.Reason = Skipped, reason
			} else if reason := inUse(opts, p.cand); reason != "" {
				p.item.Status, p.item.Reason = Skipped, reason
			} else {
				apply(ctx, &p, opts.ProtectPatterns)
			}
		}
		res.Items = append(res.Items, p.item)
		res.FreedBytes += p.item.FreedBytes
		switch p.item.Status {
		case Skipped:
			res.Skipped++
		case Failed:
			res.Failed++
		}
	}
	return res
}

func inUse(opts Options, c scan.Candidate) string {
	if opts.InUse == nil {
		return ""
	}
	paths, err := c.Paths()
	if err != nil {
		return "cannot tell every path of the cache, so cannot check its processes: " + err.Error()
	}
	return opts.InUse(paths)
}

// SnapshotAge is how old a process snapshot can be before InUseChecker takes another.
const SnapshotAge = 10 * time.Second

// InUseChecker returns a function that asks insp whether a process uses path.
// It takes a snapshot at its first call, and another at a later call
// only when the last one is older than SnapshotAge.
// When a snapshot fails, every call until the next one returns the error,
// so the caches are skipped.
func InUseChecker(ctx context.Context, insp procs.Inspector, now func() time.Time) func(path string) string {
	check := InUsePathsChecker(ctx, insp, now)
	return func(path string) string { return check([]string{path}) }
}

// InUsePathsChecker is InUseChecker for Options.InUse: it asks whether
// a process uses any of the paths of one cache, and names the first one used.
func InUsePathsChecker(ctx context.Context, insp procs.Inspector, now func() time.Time) func(paths []string) string {
	var snap *procs.Snapshot
	var err error
	var taken time.Time
	return func(paths []string) string {
		if t := now(); taken.IsZero() || t.Sub(taken) > SnapshotAge {
			snap, err = insp.Snapshot(ctx)
			taken = t
		}
		if err != nil {
			return "cannot list processes: " + err.Error()
		}
		found := snap.Find(paths)
		for _, p := range paths {
			if ms := found[filepath.Clean(p)]; len(ms) > 0 {
				return procs.Reason(p, ms)
			}
		}
		return ""
	}
}

func apply(ctx context.Context, p *planned, patterns func() ([]string, error)) {
	reason, err := scan.VerifyWith(ctx, p.root, p.cand, patterns)
	if err != nil {
		p.item.Status, p.item.Reason = Failed, err.Error()
		return
	}
	if reason != "" {
		p.item.Status, p.item.Reason = Skipped, reason
		return
	}
	if err := RemoveTree(p.item.Path); err != nil {
		left := scan.DiskUsage(p.item.Path)
		p.item.Status, p.item.Reason = Failed, err.Error()
		p.item.FreedBytes = max(0, p.item.Bytes-left)
		return
	}
	p.item.Status = Deleted
	p.item.FreedBytes = p.item.Bytes
}

// RemoveTree deletes path and everything under it.
// When permissions stop the removal, as read-only directories in
// Go's module cache do, it makes the tree writable and tries again.
// It does not follow symlinks.
func RemoveTree(path string) error {
	err := os.RemoveAll(path)
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	makeWritable(path)
	return os.RemoveAll(path)
}

// RemoveContents deletes everything in dir and keeps dir itself,
// with the entries directly in dir that keep names.
// Like RemoveTree, it makes the tree writable and tries again
// when permissions stop the removal, and it does not follow symlinks.
func RemoveContents(dir string, keep ...string) error {
	err := removeEntries(dir, keep)
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	if info, err := os.Lstat(dir); err == nil && info.IsDir() {
		addWritable(dir, info)
	}
	return removeEntries(dir, keep)
}

func removeEntries(dir string, keep []string) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, ent := range ents {
		if slices.Contains(keep, ent.Name()) {
			continue
		}
		if err := RemoveTree(filepath.Join(dir, ent.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func makeWritable(root string) {
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if info, err := d.Info(); err == nil {
			addWritable(path, info)
		}
		return nil
	})
}

// addWritable lets the owner change path: write a file,
// or list, enter, and change a directory.
func addWritable(path string, info fs.FileInfo) {
	need := fs.FileMode(0o200)
	if info.IsDir() {
		need = 0o700
	}
	if perm := info.Mode().Perm(); perm&need != need {
		_ = os.Chmod(path, perm|need)
	}
}
