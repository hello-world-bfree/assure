package decode

import (
	"strings"
	"testing"
)

func TestNormalizeRemote(t *testing.T) {
	for _, tc := range []struct {
		remote, want string
		ok           bool
	}{
		{"git@github.com:org/repo.git", "github.com/org/repo", true},
		{"ssh://git@github.com/org/repo.git", "github.com/org/repo", true},
		{"https://github.com/org/repo", "github.com/org/repo", true},
		{"https://user@GitHub.com/org/repo.git/", "github.com/org/repo", true},
		{"https://user:secret@github.com:443/org/repo", "github.com/org/repo", true},
		{"ssh://git@github.com:22/org/repo.git", "github.com/org/repo", true},
		{"https://gitlab.com/group/sub/repo.git", "gitlab.com/group/sub/repo", true},
		{"github.com:org/repo", "github.com/org/repo", true},
		{"git@host:/srv/git/repo.git", "host/srv/git/repo", true},
		{"/srv/git/repo.git", "", false},
		{"../repo", "", false},
		{"./a:b", "", false},
		{"repo", "", false},
		{"file:///srv/git/repo.git", "", false},
		{"FILE:///srv/git/repo.git", "", false},
		{"https://github.com/", "", false},
		{"https://github.com/.git", "", false},
		{"https://github.com/org/../../etc", "", false},
		{"https://github.com/org//repo", "", false},
		{"git@:org/repo", "", false},
		{"", "", false},
	} {
		got, ok := NormalizeRemote(tc.remote)
		if got != tc.want || ok != tc.ok {
			t.Errorf("NormalizeRemote(%q) = %q, %v; want %q, %v", tc.remote, got, ok, tc.want, tc.ok)
		}
	}
}

// FuzzNormalizeRemote checks the shape the user-level manifest lookup relies on: the result
// joins onto ~/.config/assure/repos/ without escaping it, carries none of the parts that differ
// between two spellings of one remote, and is a fixed point when read back as a URL.
func FuzzNormalizeRemote(f *testing.F) {
	for _, s := range []string{
		"git@github.com:org/repo.git", "ssh://git@github.com:22/org/repo.git",
		"https://user:pw@GitHub.com/org/repo.git/", "https://h/a/../b", "file:///x",
		"h:a.git.git//", "https://h//.git", "/local/path", "x@y@z:p",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, remote string) {
		got, ok := NormalizeRemote(remote)
		if !ok {
			if got != "" {
				t.Fatalf("NormalizeRemote(%q) = %q with ok false", remote, got)
			}
			return
		}
		host, path, _ := strings.Cut(got, "/")
		if strings.ContainsAny(host, "@:") || host != strings.ToLower(host) {
			t.Fatalf("NormalizeRemote(%q) = %q: host %q keeps a user, port or capital", remote, got, host)
		}
		if strings.Contains(got, "://") || strings.HasSuffix(got, ".git") || strings.HasSuffix(got, "/") {
			t.Fatalf("NormalizeRemote(%q) = %q keeps a scheme, .git or trailing slash", remote, got)
		}
		for seg := range strings.SplitSeq(path, "/") {
			if seg == "" || seg == "." || seg == ".." {
				t.Fatalf("NormalizeRemote(%q) = %q: segment %q would escape or alias the repos directory", remote, got, seg)
			}
		}
		if again, ok := NormalizeRemote("https://" + got); !ok || again != got {
			t.Fatalf("NormalizeRemote(%q) = %q, but NormalizeRemote(%q) = %q, %v", remote, got, "https://"+got, again, ok)
		}
	})
}
