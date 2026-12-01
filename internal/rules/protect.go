package rules

import (
	"fmt"
	"slices"
	"strings"
)

// ProtectPattern checks an entry of the protect list and returns it
// in a standard form: without trailing spaces that are not escaped,
// as .gitignore drops them, and without a trailing "/" or repeated slashes.
//
// An entry is a pattern with the rules of .gitignore. "*" and "?" do not
// match "/", "[...]" matches one character of a set, as Git matches it,
// and "**", or more "*", as a whole path element matches zero or more
// elements. A "!" at the start negates the pattern. After it, an entry that
// starts with "/" is anchored at the file system root, and an entry with no
// "/", other than a trailing one, matches the name of a folder at any depth.
// Any other relative entry, an entry that starts with "#", which .gitignore
// reads as a comment, "." or ".." as an element,
// and an unterminated "[" or "\" are errors.
func ProtectPattern(p string) (string, error) {
	trimmedSpace := trimTrailingSpaces(p)
	switch {
	case trimmedSpace == "":
		return "", fmt.Errorf("an entry is empty")
	case strings.HasPrefix(trimmedSpace, "#"):
		return "", fmt.Errorf("%q starts with #, which .gitignore reads as a comment; use \\# for a name that starts with #", p)
	}
	neg, body := "", trimmedSpace
	if rest, ok := strings.CutPrefix(trimmedSpace, "!"); ok {
		neg, body = "!", rest
	}
	trimmed := strings.TrimRight(body, "/")
	if strings.HasPrefix(body, "/") {
		var elems []string
		for _, e := range strings.Split(trimmed, "/") {
			if e != "" {
				elems = append(elems, e)
			}
		}
		if err := checkElems(p, elems); err != nil {
			return "", err
		}
		return neg + "/" + strings.Join(elems, "/"), nil
	}
	if trimmed == "" || strings.Contains(trimmed, "/") {
		return "", fmt.Errorf("%q must start with / or !/, or be a name without /", p)
	}
	if err := checkElems(p, []string{trimmed}); err != nil {
		return "", err
	}
	return neg + trimmed, nil
}

// trimTrailingSpaces removes the spaces at the end of p
// that a backslash does not escape, as Git does for a .gitignore line.
func trimTrailingSpaces(p string) string {
	lastSpace := -1
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case ' ':
			if lastSpace < 0 {
				lastSpace = i
			}
		case '\\':
			if i++; i >= len(p) {
				return p
			}
			lastSpace = -1
		default:
			lastSpace = -1
		}
	}
	if lastSpace >= 0 {
		return p[:lastSpace]
	}
	return p
}

func checkElems(p string, elems []string) error {
	for _, e := range elems {
		if e == "." || e == ".." {
			return fmt.Errorf("%q must not have . or .. as an element", p)
		}
		if !validElem(e) {
			return fmt.Errorf("%q: invalid pattern element %q", p, e)
		}
	}
	return nil
}

// validElem reports whether every "[" in the pattern element e
// starts a complete class and every "\" escapes a character.
func validElem(e string) bool {
	for i := 0; i < len(e); i++ {
		switch e[i] {
		case '\\':
			if i++; i >= len(e) {
				return false
			}
		case '[':
			_, width, ok := matchClass(e[i:], 0)
			if !ok {
				return false
			}
			i += width - 1
		}
	}
	return true
}

// dedupe removes each entry that appears again later in list, in one pass
// from the end. The last pattern that matches decides,
// so an earlier copy never does.
func dedupe(list []string) []string {
	seen := make(map[string]bool, len(list))
	out := make([]string, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		if !seen[list[i]] {
			seen[list[i]] = true
			out = append(out, list[i])
		}
	}
	slices.Reverse(out)
	return out
}

// ProtectedBy applies patterns, in the form that ProtectPattern returns,
// to dir, an absolute, clean, slash-separated path, as .gitignore does:
// the last pattern that matches dir decides.
// It returns that pattern and whether it protects dir;
// a negated pattern unprotects it.
// Unlike .gitignore, a pattern that matches a parent of dir does not
// apply to dir, so a negation can unprotect a folder inside one that a
// pattern protects.
func ProtectedBy(patterns []string, dir string) (pattern string, protected bool) {
	for i := len(patterns) - 1; i >= 0; i-- {
		p := patterns[i]
		body, neg := strings.CutPrefix(p, "!")
		if MatchProtect(body, dir) {
			return p, !neg
		}
	}
	return "", false
}

// MatchProtect reports whether pattern, in the form that ProtectPattern
// returns and without a "!", matches dir, an absolute, clean,
// slash-separated path. A pattern without "/" matches the last element
// of dir; an anchored pattern matches the whole of dir.
func MatchProtect(pattern, dir string) bool {
	elems := split(dir)
	if !strings.HasPrefix(pattern, "/") {
		return len(elems) > 0 && matchElem(pattern, elems[len(elems)-1])
	}
	return matchElems(split(pattern), elems)
}

func split(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

// isGlobstar reports whether a pattern element is two or more "*",
// which Git treats as "**" when it is a whole element.
func isGlobstar(e string) bool {
	return len(e) >= 2 && strings.Trim(e, "*") == ""
}

// matchElems matches path elements against pattern elements,
// where a globstar element matches zero or more path elements.
// A trailing globstar matches one or more, as "dir/**" in .gitignore
// matches what is inside dir and not dir itself.
func matchElems(pat, elems []string) bool {
	ok, _ := matchElemsSteps(pat, elems)
	return ok
}

// matchElemsSteps is matchElems, and also returns the number of
// pattern and path positions that it checked. It fills a table of
// positions once each, so a pattern with many globstars takes at most
// (len(pat)+1) * (len(elems)+1) steps, not a number that grows with
// the ways to split the path.
func matchElemsSteps(pat, elems []string) (bool, int) {
	np, ne := len(pat), len(elems)
	// match[i][j] is whether pat[i:] matches elems[j:].
	match := make([][]bool, np+1)
	for i := range match {
		match[i] = make([]bool, ne+1)
	}
	match[np][ne] = true
	steps := 0
	for i := np - 1; i >= 0; i-- {
		for j := ne; j >= 0; j-- {
			steps++
			switch {
			case isGlobstar(pat[i]) && i == np-1:
				match[i][j] = j < ne
			case isGlobstar(pat[i]):
				match[i][j] = match[i+1][j] || (j < ne && match[i][j+1])
			default:
				match[i][j] = j < ne && match[i+1][j+1] && matchElem(pat[i], elems[j])
			}
		}
	}
	return match[0][0], steps
}

// matchElem reports whether name, one path element, matches the pattern
// element p, byte by byte, as Git's wildmatch does: "*" matches any bytes,
// "?" one byte, "[...]" one byte of a class, and "\" escapes a byte.
func matchElem(p, name string) bool {
	px, nx := 0, 0
	starPx, starNx := -1, -1
	for px < len(p) || nx < len(name) {
		if px < len(p) {
			switch c := p[px]; c {
			case '*':
				starPx, starNx = px, nx
				px++
				continue
			case '?':
				if nx < len(name) {
					px++
					nx++
					continue
				}
			case '[':
				if nx < len(name) {
					ok, width, valid := matchClass(p[px:], name[nx])
					if !valid {
						return false
					}
					if ok {
						px += width
						nx++
						continue
					}
				}
			case '\\':
				if px+1 < len(p) && nx < len(name) && p[px+1] == name[nx] {
					px += 2
					nx++
					continue
				}
			default:
				if nx < len(name) && name[nx] == c {
					px++
					nx++
					continue
				}
			}
		}
		if starPx >= 0 && starNx < len(name) {
			starNx++
			px, nx = starPx+1, starNx
			continue
		}
		return false
	}
	return true
}

// posixClasses are the character classes that Git's wildmatch knows,
// with Git's own byte sets, which hold only ASCII bytes.
// A class, like a whole bracket expression, matches one byte.
var posixClasses = map[string]func(c byte) bool{
	"alnum": func(c byte) bool { return isAlpha(c) || isDigit(c) },
	"alpha": isAlpha,
	"blank": func(c byte) bool { return c == ' ' || c == '\t' },
	"cntrl": func(c byte) bool { return c < 0x20 || c == 0x7f },
	"digit": isDigit,
	"graph": func(c byte) bool { return c > 0x20 && c < 0x7f },
	"lower": func(c byte) bool { return 'a' <= c && c <= 'z' },
	"print": func(c byte) bool { return c >= 0x20 && c < 0x7f },
	"punct": func(c byte) bool { return c > 0x20 && c < 0x7f && !isAlpha(c) && !isDigit(c) },
	// Git's space class has no vertical tab or form feed.
	"space":  func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' },
	"upper":  func(c byte) bool { return 'A' <= c && c <= 'Z' },
	"xdigit": func(c byte) bool { return isDigit(c) || ('a' <= c && c <= 'f') || ('A' <= c && c <= 'F') },
}

func isAlpha(c byte) bool { return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') }
func isDigit(c byte) bool { return '0' <= c && c <= '9' }

// matchClass matches c against the class at the start of p, which starts
// with "[", as Git's wildmatch does. "!" or "^" first negates the class,
// and "]" first is a member. Each other character is a member,
// and "-" after one, and before a character other than "]", makes a range
// from it, so a descending range such as "i-a" matches only its first
// character. "[:alpha:]" is a POSIX class; "[:" with no ":]" before the next
// "]" is a "[" member. "\" escapes a character.
// It returns whether c matches, the width of the class in p,
// and false for valid when the class has no end or an unknown POSIX class,
// for which Git never matches.
func matchClass(p string, c byte) (matched bool, width int, valid bool) {
	i := 1
	negated := false
	if i < len(p) && (p[i] == '!' || p[i] == '^') {
		negated = true
		i++
	}
	var prev byte
	havePrev := false
	for first := true; ; first = false {
		if i >= len(p) {
			return false, 0, false
		}
		ch := p[i]
		if ch == ']' && !first {
			return matched != negated, i + 1, true
		}
		switch {
		case ch == '\\':
			if i++; i >= len(p) {
				return false, 0, false
			}
			ch = p[i]
			matched = matched || c == ch
			prev, havePrev = ch, true
		case ch == '-' && havePrev && i+1 < len(p) && p[i+1] != ']':
			i++
			hi := p[i]
			if hi == '\\' {
				if i++; i >= len(p) {
					return false, 0, false
				}
				hi = p[i]
			}
			matched = matched || (prev <= c && c <= hi)
			havePrev = false
		case ch == '[' && i+1 < len(p) && p[i+1] == ':':
			end := strings.IndexByte(p[i+2:], ']')
			if end < 0 {
				return false, 0, false
			}
			name := p[i+2 : i+2+end]
			if !strings.HasSuffix(name, ":") {
				// Not a POSIX class: "[" is a member.
				matched = matched || c == '['
				prev, havePrev = '[', true
				break
			}
			in, ok := posixClasses[strings.TrimSuffix(name, ":")]
			if !ok {
				return false, 0, false
			}
			matched = matched || in(c)
			i += 2 + end
			havePrev = false
		default:
			matched = matched || c == ch
			prev, havePrev = ch, true
		}
		i++
	}
}
