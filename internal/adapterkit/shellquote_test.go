package adapterkit

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestShellQuoteMakesOneWord(t *testing.T) {
	word := rapid.Map(rapid.OneOf(
		rapid.String(),
		rapid.StringOf(rapid.SampledFrom([]rune(" \t\n'\"\\$`!*?[]{}()<>|&;#~=%^-_./:,+@aZ0"))),
		rapid.SampledFrom([]string{"", "'", "''", "$HOME", "$(id)", "~", "#x", "a b", "-n", `\`, "a\nb"}),
	), func(s string) string { return strings.ReplaceAll(s, "\x00", "") })
	rapid.Check(t, func(t *rapid.T) {
		words := rapid.SliceOfN(word, 1, 6).Draw(t, "words")
		quoted := make([]string, len(words))
		for i, w := range words {
			quoted[i] = ShellQuote(w)
		}
		script := "printf '%s\\0' " + strings.Join(quoted, " ")
		out, err := exec.Command("sh", "-c", script).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", script, err, out)
		}
		if got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"); !slices.Equal(got, words) {
			t.Fatalf("the shell reads %q as %q, want %q", script, got, words)
		}
	})
}

func TestShellQuoteLeavesPlainPathsReadable(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		if w := rapid.StringMatching(`[a-zA-Z0-9_./-]{1,12}`).Draw(t, "word"); ShellQuote(w) != w {
			t.Fatalf("quoted %q", w)
		}
	})
}
