package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestUnprotectMatchesGivenAncestorByIdentity finds the pattern for
// alias/app when unprotect gets alias/app/manual, where manual is a symlink
// to docs, as the rule reference describes.
func TestUnprotectMatchesGivenAncestorByIdentity(t *testing.T) {
	home := setup(t)
	pattern := filepath.Join(home, "alias", "app")
	srv, alias := aliasSetup(t, home, pattern)
	app := filepath.Join(srv, "app")
	gitInit(t, app)
	mkfile(t, filepath.Join(app, "docs", "index.md"), "")
	if err := os.Symlink("docs", filepath.Join(app, "manual")); err != nil {
		t.Fatal(err)
	}
	mkfile(t, filepath.Join(app, ".git", "plonge-protect"), "")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"unprotect", filepath.Join(alias, "app", "manual")}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if want := "Still protected ~/srv/app: protect lists " + pattern + "\n"; !strings.HasSuffix(stdout.String(), want) {
		t.Errorf("output %q, want it to end with %q", stdout.String(), want)
	}
}

// TestProtectHelpNamesUnprotect says in the protect help that unprotect
// removes the mark.
func TestProtectHelpNamesUnprotect(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"protect", "--help"}, &stdout, &stderr); code != 0 ||
		!strings.Contains(stdout.String(), "Run plonge unprotect <dir> to remove\nthe mark") {
		t.Errorf("exit %d, help:\n%s", code, stdout.String())
	}
}
