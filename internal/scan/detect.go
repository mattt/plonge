// Package scan finds cache directories in project roots and measures them.
package scan

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mattt/plonge/internal/procs"
	"github.com/mattt/plonge/internal/rules"
)

// Candidate is a cache directory that a rule matched.
type Candidate struct {
	Path string // absolute path of the directory
	Rule string // the rule that matched, such as "dist beside package.json"
	repo string // the directory in which to run Git for this candidate
	key  string // the cache name in the rules, such as ".build" or "vendor/bundle"
	// refuse lists paths, relative to Path, at which an entry makes plonge
	// refuse the candidate, from the rule's refuse_inside entry.
	refuse []string
	// guards are the checkouts that hold the candidate, from the root's
	// checkout inward. Verify checks again that none of them is protected.
	guards []*checkout
	// patterns are the rules' protect patterns.
	patterns []string
	// managed holds the SwiftPM checkouts that Measure let through.
	managed *managedSnapshot
	// spellings are the given paths of all roots, which the patterns match.
	spellings []Spelling
	// chains are the chains of checkouts of every candidate, from any root,
	// that is the same folder on disk as this one, its own included.
	chains []observedChain
}

// Refusal is a candidate that plonge must not delete, and why.
type Refusal struct {
	Path    string `json:"path"`
	Project string `json:"project"`
	Rule    string `json:"rule"`
	Reason  string `json:"reason"`
	// Processes lists the processes that use the cache,
	// when that is why plonge refused it.
	Processes []procs.Match `json:"processes,omitempty"`
}

// SkippedRoot is a root that plonge did not scan, and why.
type SkippedRoot struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Root is the result of scanning one project root.
type Root struct {
	Path       string
	Skipped    string // why the root was skipped, or empty
	Candidates []Candidate
	Errors     []string // Git failures; the candidates they affect are left out
	// Spellings are the paths through which the user or mise gave
	// this root or folders below it, when they differ from the physical ones.
	Spellings []Spelling
	// Protected lists the checkouts whose caches Protect left out,
	// one entry for each checkout, with the number of caches.
	Protected []Protection
	// Refused lists the candidates that RefuseUsed left out
	// because a running process uses them,
	// and the ones that Measure left out
	// because they are or hold a Git repository,
	// or hold an entry at a refuse_inside path.
	Refused []Refusal
	// LastActivity is the newest activity that any source saw.
	// Detect sets it to the modification time of the Git HEAD log, else of HEAD.
	LastActivity time.Time
	// ActivitySource names the source that set LastActivity.
	ActivitySource string
	// Busy is true when a coding agent is working in the root right now,
	// or when an activity source failed.
	Busy bool
}

// SourceGit is the activity source for a project's Git history.
const SourceGit = "git"

// The statuses of a Source.
const (
	SourceUsed    = "used"
	SourceSkipped = "skipped"
	// SourceFailed means the source is present but plonge cannot read it.
	SourceFailed = "failed"
)

// Source says whether plonge could read one source of agent activity.
type Source struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// Detect walks root and returns the candidates that Git ignores
// and that hold no tracked files.
// It finds the checkouts that hold each candidate;
// call Protect on the results of all roots, as Run does,
// to leave out the candidates in protected checkouts.
// Call Measure on the result to size the candidates
// and to refuse the ones that hold a Git repository or a refuse_inside path.
// It does not follow symlinks, does not enter a directory in the skip list,
// and does not descend into a candidate.
func Detect(ctx context.Context, root string, r rules.Rules) Root {
	res := Root{Path: root}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		res.Skipped = "not a directory"
		return res
	}
	rootCk, err := discover(ctx, root)
	if err != nil {
		// Skip a root only as "not in a Git work tree" when Git proves it;
		// a Git that refuses a checkout, as for dubious ownership, does not.
		if inside, why := InRepository(ctx, root); why != nil {
			res.Skipped = "cannot tell whether it is in a Git work tree: " + why.Error()
		} else if inside {
			res.Skipped = "cannot use its Git checkout: " + err.Error()
		} else {
			res.Skipped = "not in a Git work tree"
		}
		return res
	}
	out, _, err := git(ctx, root, nil, "rev-parse", "--path-format=absolute", "--git-path", "logs/HEAD", "--git-path", "HEAD")
	if lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); err == nil && len(lines) == 2 {
		res.LastActivity = lastActivity(root, lines)
		if !res.LastActivity.IsZero() {
			res.ActivitySource = SourceGit
		}
	}
	chains := newChains(ctx, root, rootCk)

	found, repos := walk(root, r)
	byRepo := map[string][]Candidate{}
	for _, c := range found {
		c.repo = repoFor(c.Path, root, repos)
		byRepo[c.repo] = append(byRepo[c.repo], c)
	}
	repoDirs := make([]string, 0, len(byRepo))
	for dir := range byRepo {
		repoDirs = append(repoDirs, dir)
	}
	sort.Strings(repoDirs)
	for _, dir := range repoDirs {
		kept, err := filterIgnored(ctx, dir, byRepo[dir])
		if err != nil {
			res.Errors = append(res.Errors, err.Error())
			continue
		}
		for _, c := range kept {
			c.guards = chains.chain(c.Path, repos)
			res.Candidates = append(res.Candidates, c)
		}
	}
	return res
}

// walk finds the directories under root that a rule matches,
// and the nested repositories (directories with a .git entry) under root.
func walk(root string, r rules.Rules) ([]Candidate, []string) {
	var found []Candidate
	var repos []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() && path != root {
				return fs.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		if path == root {
			return nil
		}
		name := d.Name()
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return fs.SkipDir
		}
		key, rule := r.Match(filepath.ToSlash(rel), func(dir, marker string) bool {
			return hasEntry(filepath.Join(root, filepath.FromSlash(dir)), marker)
		})
		if key != "" {
			// A path rule such as vendor/bundle keys its entries by the whole path,
			// not by the directory's own name.
			found = append(found, Candidate{Path: path, Rule: rule, key: key, refuse: r.RefuseInside[key],
				patterns: r.Protect, managed: &managedSnapshot{}})
			return fs.SkipDir
		}
		if slices.Contains(r.Skip, name) {
			return fs.SkipDir
		}
		if _, err := os.Lstat(filepath.Join(path, ".git")); err == nil {
			repos = append(repos, path)
		}
		return nil
	})
	return found, repos
}

// hasEntry reports whether dir holds an entry named marker,
// or, when marker is a pattern, an entry whose name matches it.
func hasEntry(dir, marker string) bool {
	if !rules.IsPattern(marker) {
		_, err := os.Lstat(filepath.Join(dir, marker))
		return err == nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if ok, _ := filepath.Match(marker, e.Name()); ok {
			return true
		}
	}
	return false
}

// repoFor returns the innermost nested repository that holds path, or root.
func repoFor(path, root string, repos []string) string {
	best := root
	for _, repo := range repos {
		if strings.HasPrefix(path, repo+string(filepath.Separator)) && len(repo) > len(best) {
			best = repo
		}
	}
	return best
}

// argBatch limits how many paths go on one Git command line.
const argBatch = 256

// filterIgnored keeps the candidates that Git in dir ignores
// and that have no tracked files.
func filterIgnored(ctx context.Context, dir string, cands []Candidate) ([]Candidate, error) {
	rel := make(map[string]Candidate, len(cands))
	var input []byte
	for _, c := range cands {
		p, err := filepath.Rel(dir, c.Path)
		if err != nil {
			return nil, err
		}
		p = filepath.ToSlash(p)
		rel[p] = c
		input = append(input, p...)
		input = append(input, 0)
	}
	out, code, err := git(ctx, dir, input, "check-ignore", "--stdin", "-z")
	if err != nil && code != 1 { // 1 means that no path is ignored
		return nil, err
	}
	var ignored []string
	for _, p := range splitNUL(out) {
		if _, ok := rel[p]; ok {
			ignored = append(ignored, p)
		}
	}
	sort.Strings(ignored)

	tracked := map[string]bool{}
	for i := 0; i < len(ignored); i += argBatch {
		batch := ignored[i:min(i+argBatch, len(ignored))]
		args := append([]string{"ls-files", "-z", "--"}, batch...)
		out, _, err := gitLiteral(ctx, dir, args...)
		if err != nil {
			return nil, err
		}
		for _, f := range splitNUL(out) {
			for _, p := range batch {
				if f == p || strings.HasPrefix(f, p+"/") {
					tracked[p] = true
				}
			}
		}
	}

	var kept []Candidate
	for _, p := range ignored {
		if !tracked[p] {
			kept = append(kept, rel[p])
		}
	}
	return kept, nil
}
