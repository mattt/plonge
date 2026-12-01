package scan

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

// Verify checks again that a candidate is safe to delete, right before deletion.
// The candidate must come from Detect on root.
// It returns a reason when the candidate has changed and must be skipped,
// and an error when the check itself failed.
// It applies the protect patterns of the scan; see VerifyWith.
func Verify(ctx context.Context, root string, c Candidate) (reason string, err error) {
	return VerifyWith(ctx, root, c, nil)
}

// VerifyWith is Verify, but when patterns is not nil, it calls patterns
// for the protect patterns after every other check, just before
// it checks protection, so that a pattern added during the slower checks counts.
// A failed call skips the candidate.
func VerifyWith(ctx context.Context, root string, c Candidate, patterns func() ([]string, error)) (reason string, err error) {
	info, err := os.Lstat(c.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return "no longer exists", nil
		}
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "is now a symlink", nil
	}
	if !info.IsDir() {
		return "is no longer a directory", nil
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	realParent, err := filepath.EvalSymlinks(filepath.Dir(c.Path))
	if err != nil {
		return "", err
	}
	if !Inside(filepath.Join(realParent, filepath.Base(c.Path)), realRoot) {
		return "is no longer inside its root", nil
	}
	kept, err := filterIgnored(ctx, c.repo, []Candidate{c})
	if err != nil {
		return "", err
	}
	if len(kept) == 0 {
		return "is no longer ignored by Git, or now contains a tracked file", nil
	}
	// The enclosing repository does not see a repository inside the candidate,
	// so look for one before deleting its commits and uncommitted work.
	// A SwiftPM checkout can change after the scan, so check it again.
	if _, reason := guardCache(ctx, c, false); reason != "" {
		return reason, nil
	}
	verifyStep("guard")
	if reason := insideRefusal(c); reason != "" {
		return reason, nil
	}
	// Last, just before deletion: read the patterns again, list the
	// SwiftPM checkouts again, find the enclosing checkouts again,
	// and check them all, since any of them may have changed
	// during the slower checks above.
	if patterns != nil {
		verifyStep("reload")
		p, err := patterns()
		if err != nil {
			return "protected: cannot read the protect patterns: " + err.Error(), nil
		}
		c.patterns = p
	}
	reason, managed := listManaged(c)
	if reason != "" {
		return reason, nil
	}
	if reason := protectRefusal(ctx, root, c, managed); reason != "" {
		return reason, nil
	}
	return "", nil
}

// verifyStep lets a test see the order of VerifyWith's checks.
var verifyStep = func(step string) {}

// Inside reports whether path is strictly below dir.
func Inside(path, dir string) bool {
	return strings.HasPrefix(path, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}
