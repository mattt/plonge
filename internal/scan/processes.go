package scan

import (
	"context"
	"path/filepath"
	"slices"

	"github.com/mattt/plonge/internal/procs"
)

// SourceProcesses is the activity source for running processes.
const SourceProcesses = "processes"

// RefuseUsed moves each candidate that a running process uses
// from Candidates to Refused, with the processes in the refusal.
// When the inspector fails, every root that was scanned is busy,
// because a process might use any cache.
func RefuseUsed(ctx context.Context, roots []Root, insp procs.Inspector) Source {
	snap, err := insp.Snapshot(ctx)
	if err != nil {
		for i := range roots {
			if roots[i].Skipped == "" {
				roots[i].Busy = true
			}
		}
		return Source{Name: SourceProcesses, Status: SourceFailed, Reason: err.Error()}
	}
	// A process can name a cache by any path that leads to it, such as
	// the path of a root given through a symlink, and Find does not resolve
	// the paths on command lines, so ask about each path of each cache.
	// Two roots can reach one cache by different paths; join their paths,
	// so that a process that uses any of them refuses every copy.
	var all []string
	paths := map[string][]string{} // cache identity -> paths
	why := map[string]string{}
	for _, r := range roots {
		for _, c := range r.Candidates {
			k := pathKey(c.Path)
			ps, err := c.Paths()
			if err != nil {
				why[k] = "cannot tell every path of the cache, so cannot check its processes: " + err.Error()
			}
			for _, p := range ps {
				if !slices.Contains(paths[k], p) {
					paths[k] = append(paths[k], p)
					all = append(all, p)
				}
			}
		}
	}
	used := snap.Find(all)
	for i := range roots {
		r := &roots[i]
		var kept []Candidate
		for _, c := range r.Candidates {
			k := pathKey(c.Path)
			if reason := why[k]; reason != "" {
				r.Refused = append(r.Refused, Refusal{Path: c.Path, Project: r.Path, Rule: c.Rule, Reason: reason})
				continue
			}
			if p, ms := firstUsed(paths[k], used); len(ms) > 0 {
				r.Refused = append(r.Refused, Refusal{
					Path: c.Path, Project: r.Path, Rule: c.Rule,
					Reason: procs.Reason(p, ms), Processes: ms,
				})
				continue
			}
			kept = append(kept, c)
		}
		r.Candidates = kept
	}
	return Source{Name: SourceProcesses, Status: SourceUsed}
}

// firstUsed returns the first of paths that a process in used uses,
// with those processes, or no processes.
func firstUsed(paths []string, used map[string][]procs.Match) (string, []procs.Match) {
	for _, p := range paths {
		if ms := used[filepath.Clean(p)]; len(ms) > 0 {
			return p, ms
		}
	}
	return "", nil
}
