package adapterkit

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestHunkRangesMatchesModel(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var diff strings.Builder
		diff.WriteString("diff --git a/x.py b/x.py\n--- a/x.py\n+++ b/x.py\n")
		var want [][2]int
		for range rapid.IntRange(0, 4).Draw(t, "hunks") {
			start, count := rapid.IntRange(1, 500).Draw(t, "start"), rapid.IntRange(0, 4).Draw(t, "count")
			plus := fmt.Sprintf("+%d,%d", start, count)
			if count == 1 && rapid.Bool().Draw(t, "short") {
				plus = fmt.Sprintf("+%d", start)
			}
			fmt.Fprintf(&diff, "@@ -%d,%d %s @@ def f():\n-old @@ -9 +9 @@\n+new\n", start, rapid.IntRange(0, 3).Draw(t, "old"), plus)
			if count > 0 {
				want = append(want, [2]int{start, start + count - 1})
			}
		}
		got, err := HunkRanges([]byte(diff.String()))
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("HunkRanges = %v, %v; want %v\n%s\nthe changed lines are the new-side ranges of git diff -U0; a pure deletion (count 0) changes no line that remains, and only lines starting with @@ are headers", got, err, want, diff.String())
		}
	})
}

func TestHunkRangesRejectsNumbersTooLargeForInt(t *testing.T) {
	huge := strings.Repeat("9", 30)
	for _, header := range []string{"@@ -1 +" + huge + " @@", "@@ -1 +1," + huge + " @@"} {
		if got, err := HunkRanges([]byte(header + "\n+x\n")); err == nil || got != nil || !strings.Contains(err.Error(), header) {
			t.Errorf("HunkRanges(%q) = %v, %v; want an error naming the hunk, because a skipped hunk leaves changed lines unmutated", header, got, err)
		}
	}
}
