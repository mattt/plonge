package rules

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestLoadProtect(t *testing.T) {
	r, err := Load(writeRules(t, `protect = ["/srv/**", "bot", "!/srv//keep/", "/srv/*/", "bot/ ", "!keep", "/sp\\ "]`))
	if err != nil {
		t.Fatal(err)
	}
	// Order stays, and only the last copy of a repeated entry is kept.
	if want := []string{"/srv/**", "!/srv/keep", "/srv/*", "bot", "!keep", `/sp\ `}; !slices.Equal(r.Protect, want) {
		t.Errorf("protect = %q, want %q", r.Protect, want)
	}
	if len(Default().Protect) != 0 {
		t.Errorf("default protect = %q", Default().Protect)
	}
	for p, want := range map[string]string{
		"":                 "an entry is empty",
		"/":                "",
		"!/srv/app":        "",
		"!bot":             "",
		`\!bot`:            "",
		"/srv/[[:alpha:]]": "",
		"/srv/[[:]x":       "",
		"/srv/app  ":       "",
		"#bot":             "starts with #",
		`\#bot`:            "",
		"   ":              "an entry is empty",
		"!":                "must start with / or !/, or be a name without /",
		"srv/app":          "must start with / or !/, or be a name without /",
		"!srv/app":         "must start with / or !/, or be a name without /",
		"~/app":            "must start with / or !/",
		"**/bot":           "must start with / or !/",
		"./bot":            "must start with / or !/",
		"..":               "must not have . or ..",
		"/srv/../x":        "must not have . or ..",
		"/srv/[a":          "invalid pattern element",
		"/srv/[[:nope:]]":  "invalid pattern element",
		`/srv/a\`:          "invalid pattern element",
	} {
		_, err := Load(writeRules(t, "protect = ["+strconv.Quote(p)+"]\n"))
		if want == "" {
			if err != nil {
				t.Errorf("Load(%q): %v", p, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "protect: ") || !strings.Contains(err.Error(), want) {
			t.Errorf("Load(%q): err = %v, want %s", p, err, want)
		}
	}
}

func TestMatchProtect(t *testing.T) {
	tests := []struct {
		pattern, dir string
		want         bool
	}{
		{"/srv/app", "/srv/app", true},
		{"/srv/app", "/srv/app2", false},
		{"/srv/app", "/srv/app/sub", false},
		{"/srv/app", "/srv", false},
		{"/srv/*", "/srv/app", true},
		{"/srv/*", "/srv", false},
		{"/srv/*", "/srv/app/sub", false},
		{"/srv/**", "/srv/app", true},
		{"/srv/**", "/srv/app/sub", true},
		{"/srv/**", "/srv", false},
		{"/srv/**/bot", "/srv/bot", true},
		{"/srv/**/bot", "/srv/a/b/bot", true},
		{"/srv/**/bot", "/srv/a/bot2", false},
		{"/srv/app?", "/srv/app2", true},
		{"/srv/app[0-9]", "/srv/app2", true},
		{"/srv/app[0-9]", "/srv/appx", false},
		{"/srv/[!a]*", "/srv/bot", true},
		{"/srv/[!a]*", "/srv/api", false},
		{"/srv/[^a]*", "/srv/api", false},
		{"/srv/[[:upper:]]*", "/srv/Bot", true},
		{"/srv/[[:upper:]]*", "/srv/bot", false},
		{"/srv/[[:digit:][:lower:]]x", "/srv/7x", true},
		{`/srv/\*`, "/srv/*", true},
		{`/srv/\*`, "/srv/a", false},
		{"bot", "/srv/bot", true},
		{"bot", "/home/u/code/bot", true},
		{"bot", "/srv/bot/sub", false},
		{"bot", "/srv/bot2", false},
		{"*-svc", "/opt/api-svc", true},
		{"a*b*c", "/x/aXbYc", true},
		{"a*b*c", "/x/abX", false},
		{"*", "/", false},
		{"/", "/", true},
	}
	for _, tt := range tests {
		if got := MatchProtect(tt.pattern, tt.dir); got != tt.want {
			t.Errorf("MatchProtect(%q, %q) = %v, want %v", tt.pattern, tt.dir, got, tt.want)
		}
	}
}

func TestProtectedBy(t *testing.T) {
	patterns := []string{"/srv/**", "!/srv/a/b", "!scratch", "/srv/a/b/c"}
	for dir, want := range map[string]string{
		"/srv/a":         "/srv/**",
		"/srv/a/b":       "", // a negation applies to the folder itself, not only to what is inside
		"/srv/a/b/c":     "/srv/a/b/c",
		"/srv/x/scratch": "",
		"/opt/a":         "",
	} {
		p, ok := ProtectedBy(patterns, dir)
		if got := map[bool]string{true: p}[ok]; got != want {
			t.Errorf("ProtectedBy(%s) = %q, %v; want %q", dir, p, ok, want)
		}
	}
}

// TestProtectMatchesGit compares the patterns with git check-ignore
// for folders directly in a repository, where .gitignore and protect
// follow the same rules.
func TestProtectMatchesGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	repo := t.TempDir()
	gitCmd := func(stdin string, args ...string) error {
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "core.ignorecase=false"}, args...)...)
		cmd.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "HOME=" + repo, "PATH=" + os.Getenv("PATH")}
		cmd.Stdin = strings.NewReader(stdin)
		return cmd.Run()
	}
	if err := gitCmd("", "init", "-q"); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		patterns []string
		names    []string
	}{
		{[]string{"/[!a]*"}, []string{"abc", "bcd", "!x"}},
		{[]string{"/[^a]*"}, []string{"abc", "bcd"}},
		{[]string{"/[[:alpha:]]x"}, []string{"ax", "Zx", "1x", "-x"}},
		{[]string{"/[[:digit:][:upper:]]*"}, []string{"A1", "9z", "b"}},
		{[]string{"/[![:alnum:]]*"}, []string{"_a", "a_", "9"}},
		{[]string{"/[[:punct:]][[:xdigit:]]"}, []string{"-f", "-g", "af"}},
		{[]string{"/[]a]"}, []string{"]", "a", "b"}},
		{[]string{"/[!]a]"}, []string{"]", "a", "b"}},
		{[]string{"/[a-c]x", "/[!d-f]y"}, []string{"bx", "dx", "ay", "ey"}},
		{[]string{`/\*`, `/a\?`}, []string{"*", "x", "a?", "ab"}},
		{[]string{"/a*b*c", "/*.svc"}, []string{"aXbYc", "abc", "abX", "api.svc", "svc"}},
		{[]string{"/*", "!/keep", "!/[k]eep2"}, []string{"keep", "keep2", "other"}},
		{[]string{"!/x", "/x"}, []string{"x", "y"}},
		{[]string{"[0-9]*", "!7*"}, []string{"1a", "7a", "a1"}},
		// A descending range matches only its first character.
		{[]string{"/[i-a]nternal"}, []string{"internal", "anternal", "enternal"}},
		{[]string{"/[a-c-e]"}, []string{"b", "-", "d", "e"}},
		{[]string{"/[[:alpha:]-z]"}, []string{"-", "q", "1"}},
		// A name that starts with ":" would be pathspec magic to check-ignore.
		{[]string{"/a[[:]x", "/b[[:a]y"}, []string{"a[x", "a:x", "ax", "bay", "b[y", "b:y"}},
		// Unescaped trailing spaces are dropped; an escaped one stays.
		{[]string{"/foo  ", "/bar\\ "}, []string{"foo", "foo ", "bar", "bar "}},
		// More than two "*" as a whole element work as "**".
		{[]string{"/a/***/b", "/c/***"}, []string{"a/b", "a/x/y/b", "a/x/y/c", "c", "c/d"}},
		{[]string{"/d/x***"}, []string{"d/xy", "d/x"}},
	}
	for _, tt := range tests {
		if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(strings.Join(tt.patterns, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var normal []string
		for _, p := range tt.patterns {
			n, err := ProtectPattern(p)
			if err != nil {
				t.Fatal(err)
			}
			normal = append(normal, n)
		}
		for _, name := range tt.names {
			err := gitCmd("", "check-ignore", "--no-index", "-q", "--", name)
			var exit *exec.ExitError
			if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
				t.Fatalf("git check-ignore %s: %v", name, err)
			}
			want := err == nil
			if _, got := ProtectedBy(normal, "/"+name); got != want {
				t.Errorf("patterns %q, %q: protected %v, git ignores it: %v", tt.patterns, name, got, want)
			}
		}
	}
}

// TestMatchElemsIsBounded matches a pattern of many globstars against
// a long path that it does not match. Retrying every split of the path
// would take more steps than there are atoms in the universe.
func TestMatchElemsIsBounded(t *testing.T) {
	var pat, elems []string
	for range 40 {
		pat = append(pat, "**", "a*")
	}
	pat = append(pat, "z")
	for range 200 {
		elems = append(elems, "ab")
	}
	ok, steps := matchElemsSteps(pat, elems)
	if limit := (len(pat) + 1) * (len(elems) + 1); ok || steps > limit {
		t.Errorf("match %v in %d steps, want false in at most %d", ok, steps, limit)
	}
	if ok, _ := matchElemsSteps(pat[:len(pat)-1], elems); !ok {
		t.Error("the pattern without its last element does not match")
	}
}

// TestPOSIXClassesMatchGit compares each POSIX class with git check-ignore
// for every byte but NUL and "/", one byte after "x".
func TestPOSIXClassesMatchGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	repo := t.TempDir()
	gitCmd := func(stdin []byte, args ...string) ([]byte, error) {
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "core.ignorecase=false"}, args...)...)
		cmd.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "HOME=" + repo, "PATH=" + os.Getenv("PATH")}
		cmd.Stdin = bytes.NewReader(stdin)
		return cmd.Output()
	}
	if _, err := gitCmd(nil, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	var names [][]byte
	var input []byte
	for b := 1; b < 256; b++ {
		if b == '/' {
			continue
		}
		name := []byte{'x', byte(b)}
		names = append(names, name)
		input = append(append(input, name...), 0)
	}
	for class := range posixClasses {
		pattern := "/x[[:" + class + ":]]"
		if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(pattern+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := gitCmd(input, "check-ignore", "--no-index", "-z", "--stdin")
		var exit *exec.ExitError
		if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
			t.Fatalf("git check-ignore: %v", err)
		}
		ignored := map[string]bool{}
		for _, p := range bytes.Split(out, []byte{0}) {
			ignored[string(p)] = true
		}
		for _, name := range names {
			if got := MatchProtect(pattern, "/"+string(name)); got != ignored[string(name)] {
				t.Errorf("[[:%s:]] and byte %#02x: protect %v, git %v", class, name[1], got, ignored[string(name)])
			}
		}
	}
}
