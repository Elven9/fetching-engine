package profile

import (
	"errors"
	"strings"
)

// ValidatePathGlob checks a routing.data_paths glob: it must start with "/" and must not contain
// "***".
func ValidatePathGlob(pattern string) error {
	switch {
	case pattern == "":
		return errors.New("empty glob")
	case !strings.HasPrefix(pattern, "/"):
		return errors.New("glob must start with /")
	case strings.Contains(pattern, "***"):
		return errors.New("glob must not contain ***")
	}
	return nil
}

// MatchPath reports whether a URL path matches a data_paths glob. "*" matches any run of
// characters within one segment (no "/"), "**" matches any run of characters across segments.
// Every other character is literal.
func MatchPath(pattern, path string) bool {
	return match(pattern, path, true)
}

// MatchWildcard reports whether s matches pattern, where "*" matches any run of characters
// (including "/"). Used for session.login_url.
func MatchWildcard(pattern, s string) bool {
	return match(strings.ReplaceAll(pattern, "**", "*"), s, false)
}

func match(p, s string, segments bool) bool {
	for len(p) > 0 {
		if p[0] != '*' {
			if len(s) == 0 || s[0] != p[0] {
				return false
			}
			p, s = p[1:], s[1:]
			continue
		}
		cross := !segments
		if segments && strings.HasPrefix(p, "**") {
			cross = true
			p = p[2:]
		} else {
			p = p[1:]
		}
		for i := 0; i <= len(s); i++ {
			if match(p, s[i:], segments) {
				return true
			}
			if i < len(s) && !cross && s[i] == '/' {
				return false
			}
		}
		return false
	}
	return len(s) == 0
}
