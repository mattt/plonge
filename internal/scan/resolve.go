package scan

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// Spelling is a path as the user or mise gave it, or a folder on the way
// to it, and the physical folder, with symlinks resolved, that it names.
type Spelling struct {
	Path string `json:"path"` // the physical folder
	As   string `json:"as"`   // the path as given
	// Root is true for a root as the user or mise gave it,
	// and false for a folder above one.
	Root bool `json:"root"`
	// unsure, when set, says why plonge could not resolve the given path
	// below As, so a folder at or below Path may have spellings that it
	// cannot see.
	unsure string
}

// ResolveRoots resolves each root to its physical path, with symlinks
// resolved, and removes duplicates: two roots are one when their physical
// paths are the same. Roots that reach one folder by different physical
// paths, such as a bind mount or another case of the same name, stay
// separate, so that each path is scanned with the checkouts around it;
// Protect, RefuseUsed, and OnePerCache then decide about each cache once.
// A root that does not exist stays as given, cleaned,
// so that the scan reports why it skipped it.
// A root that plonge cannot resolve for another reason is in failed,
// with the reason, and not in physical.
// It returns the physical roots, sorted, and the spellings: each root
// given by a different path than its physical one, and each folder
// above a root whose path differs from its physical one.
func ResolveRoots(roots []string) (physical []string, spellings []Spelling, failed []SkippedRoot) {
	add := func(sp Spelling) {
		if sp.As != sp.Path && !slices.Contains(spellings, sp) {
			spellings = append(spellings, sp)
		}
	}
	for _, r := range roots {
		given := filepath.Clean(r)
		lastPath, lastAs := "/", "/"
		resolvedAll := true
		for _, prefix := range prefixes(given) {
			resolved, err := filepath.EvalSymlinks(prefix)
			if errors.Is(err, fs.ErrNotExist) {
				break
			}
			if err != nil {
				add(Spelling{Path: lastPath, As: lastAs, unsure: err.Error()})
				resolvedAll = false
				break
			}
			add(Spelling{Path: resolved, As: prefix})
			lastPath, lastAs = resolved, prefix
		}
		resolved, err := filepath.EvalSymlinks(given)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			resolved = given
		case err != nil:
			if resolvedAll {
				add(Spelling{Path: lastPath, As: lastAs, unsure: err.Error()})
			}
			failed = append(failed, SkippedRoot{Path: given, Reason: "cannot resolve its path: " + err.Error()})
			continue
		}
		if !slices.Contains(physical, resolved) {
			physical = append(physical, resolved)
		}
		add(Spelling{Path: resolved, As: given, Root: true})
	}
	slices.Sort(physical)
	return physical, spellings, failed
}

// prefixes returns the folders above path, from the top down,
// without the top of the file system.
func prefixes(path string) []string {
	var out []string
	for d := filepath.Dir(path); d != filepath.Dir(d); d = filepath.Dir(d) {
		out = append(out, d)
	}
	slices.Reverse(out)
	return out
}

// spellingsOf returns the other paths, from spellings, that name the
// physical folder path: a given path that is path, or that path is inside,
// with the rest of path joined to it, or each ancestor of a given path
// inside path that is the same folder on disk as path.
// It returns an error, with the paths that it found, when it cannot read
// a folder that it must compare, or when a given path could not be resolved
// below a folder that is path or holds it.
func spellingsOf(path string, spellings []Spelling) ([]string, error) {
	var out []string
	var errs []error
	add := func(s string) {
		if s != path && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	var target os.FileInfo
	for _, sp := range spellings {
		switch {
		case path == sp.Path || Inside(path, sp.Path):
			if sp.unsure != "" {
				errs = append(errs, fmt.Errorf("cannot resolve a path given below %s: %s", sp.As, sp.unsure))
				continue
			}
			// The rest of a physical path has no symlinks,
			// so the spelling joined to it leads to path.
			if rel, err := filepath.Rel(sp.Path, path); err == nil {
				add(filepath.Join(sp.As, rel))
			}
		case Inside(sp.Path, path):
			// Folders of the given path lead to path, but their names below
			// it can differ, as through a symlink to a sibling or to ".".
			if target == nil {
				info, err := os.Stat(path)
				if err != nil {
					return out, fmt.Errorf("cannot read %s: %w", path, err)
				}
				target = info
			}
			for a := filepath.Dir(sp.As); ; a = filepath.Dir(a) {
				if info, err := os.Stat(a); err != nil {
					errs = append(errs, fmt.Errorf("cannot read %s, part of the path %s: %w", a, sp.As, err))
				} else if os.SameFile(info, target) {
					add(a)
				}
				if a == filepath.Dir(a) {
					break
				}
			}
		}
	}
	return out, errors.Join(errs...)
}

// spellingsWithin returns the spellings for the folders at or below root.
func spellingsWithin(root string, spellings []Spelling) []Spelling {
	var out []Spelling
	for _, sp := range spellings {
		if sp.Path == root || Inside(sp.Path, root) {
			out = append(out, sp)
		}
	}
	return out
}
