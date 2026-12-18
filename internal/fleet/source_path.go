package fleet

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Validate the originating platform's path without resolving or opening it.
// The console may run on Linux while the reporting host runs Windows.
func ValidSourcePath(s string) bool {
	if len(s) == 0 || len(s) > 4096 || !utf8.ValidString(s) || strings.Contains(s, "://") {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return false
		}
	}
	switch {
	case strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//"):
		if s == "/" {
			return true
		}
		s = s[1:]
	case strings.HasPrefix(s, "\\\\"):
		s = strings.ReplaceAll(s[2:], "\\", "/")
		if strings.Count(s, "/") < 1 || strings.HasPrefix(s, "?/") || strings.Contains(s, ":") {
			return false
		}
	case len(s) >= 3 && (s[0] >= 'A' && s[0] <= 'Z' || s[0] >= 'a' && s[0] <= 'z') && s[1] == ':' && (s[2] == '\\' || s[2] == '/'):
		if len(s) == 3 {
			return true
		}
		s = strings.ReplaceAll(s[3:], "\\", "/")
		if strings.Contains(s, ":") {
			return false
		}
	default:
		return false
	}
	for _, part := range strings.Split(strings.TrimSuffix(s, "/"), "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}
