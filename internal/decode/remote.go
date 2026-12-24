package decode

import (
	"regexp"
	"strings"
)

var urlScheme = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]*)://`)

// NormalizeRemote maps a git remote URL to host/path: no scheme, user, password or port, no
// trailing ".git" or "/", host lowercased. It reports false for a local path, a file:// URL, and
// anything whose host/path could not name a directory under the user's config: an empty host or
// path, or a path segment that is empty, "." or "..", which would escape it once joined.
func NormalizeRemote(remote string) (string, bool) {
	var host, path string
	if m := urlScheme.FindStringSubmatch(remote); m != nil {
		if strings.EqualFold(m[1], "file") {
			return "", false
		}
		rest := remote[len(m[0]):]
		authority, p, _ := strings.Cut(rest, "/")
		if i := strings.LastIndex(authority, "@"); i >= 0 {
			authority = authority[i+1:]
		}
		host, _, _ = strings.Cut(authority, ":")
		path = p
	} else {
		// git reads host:path as scp-style only when no slash precedes the first colon;
		// otherwise it is a local path.
		before, after, found := strings.Cut(remote, ":")
		if !found || strings.Contains(before, "/") {
			return "", false
		}
		if i := strings.LastIndex(before, "@"); i >= 0 {
			before = before[i+1:]
		}
		host, path = before, after
	}
	host = strings.ToLower(host)
	for {
		trimmed := strings.TrimSuffix(strings.TrimSuffix(path, "/"), ".git")
		if trimmed == path {
			break
		}
		path = trimmed
	}
	path = strings.TrimLeft(path, "/")
	if !validSegment(host) || strings.ContainsAny(host, "@:[]") || path == "" {
		return "", false
	}
	for seg := range strings.SplitSeq(path, "/") {
		if !validSegment(seg) {
			return "", false
		}
	}
	return host + "/" + path, true
}

func validSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsFunc(s, func(r rune) bool {
		return r == '\\' || r < 0x20 || r == 0x7f
	})
}
