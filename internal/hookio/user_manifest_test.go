package hookio

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// userLevelRepo is a git repository whose origin is github.com/org/repo, with HOME pointing at
// an empty directory. It returns the repository and the path of its user-level manifest, which
// the caller writes.
func userLevelRepo(t *testing.T) (root, userManifest string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@github.com:org/repo.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return root, filepath.Join(home, ".config", "assure", "repos", "github.com", "org", "repo", "assurance.yaml")
}

func sessionContext(t *testing.T, root string) string {
	t.Helper()
	code, out, stderr := hook("session-start", payload(t, "session-start-startup", root, nil))
	ctx, _ := out["hookSpecificOutput"].(map[string]any)["additionalContext"].(string)
	if code != 0 || ctx == "" {
		t.Fatalf("SessionStart got %d %v %s", code, out, stderr)
	}
	return ctx
}

func TestSessionStartWithOnlyUserLevelManifest(t *testing.T) {
	root, user := userLevelRepo(t)
	setPath(t)
	writeFile(t, filepath.Dir(user), "assurance.yaml", manifest)
	if ctx := sessionContext(t, root); !strings.Contains(ctx, "Default level: B") {
		t.Fatalf("context %q; a user-level manifest alone must inject the level map", ctx)
	}
	if _, err := os.Stat(filepath.Join(root, ".assure")); err == nil {
		t.Fatal("SessionStart under a user-level manifest created .assure/ in the work tree")
	}
}

func TestSessionStartWarnsWhenBothManifestsApply(t *testing.T) {
	root, user := userLevelRepo(t)
	setPath(t)
	writeFile(t, filepath.Dir(user), "assurance.yaml", manifest)
	writeFile(t, root, "assurance.yaml", manifest)
	if ctx := sessionContext(t, root); !strings.Contains(ctx, "warning:") || !strings.Contains(ctx, user) {
		t.Fatalf("context %q; the hook's stderr is not shown, so the warning naming the ignored %s goes in the injected text", ctx, user)
	}
}

func TestHookSilentWhenNoUserLevelManifestApplies(t *testing.T) {
	root, user := userLevelRepo(t)
	setPath(t)
	other := filepath.Join(filepath.Dir(filepath.Dir(user)), "other", "assurance.yaml")
	writeFile(t, filepath.Dir(other), "assurance.yaml", manifest)
	for _, name := range []string{"session-start-startup", "stop-first"} {
		if code, out, stderr := hook(eventFor(name), payload(t, name, root, nil)); code != 0 || out != nil || stderr != "" {
			t.Fatalf("%s: got %d %v %q; the shim now starts the binary whenever user-level manifests exist, so the binary must be silent when none applies", name, code, out, stderr)
		}
	}
}
