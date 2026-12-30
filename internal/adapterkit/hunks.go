package adapterkit

import (
	"fmt"
	"regexp"
	"strconv"
)

var hunkHeader = regexp.MustCompile(`(?m)^@@ -[0-9]+(?:,[0-9]+)? \+([0-9]+)(?:,([0-9]+))? @@`)

func HunkRanges(diff []byte) ([][2]int, error) {
	var out [][2]int
	for _, m := range hunkHeader.FindAllSubmatch(diff, -1) {
		start, err := strconv.Atoi(string(m[1]))
		if err != nil {
			return nil, fmt.Errorf("git diff hunk %q: %w", m[0], err)
		}
		count := 1
		if len(m[2]) > 0 {
			if count, err = strconv.Atoi(string(m[2])); err != nil {
				return nil, fmt.Errorf("git diff hunk %q: %w", m[0], err)
			}
		}
		if count > 0 {
			out = append(out, [2]int{start, start + count - 1})
		}
	}
	return out, nil
}
