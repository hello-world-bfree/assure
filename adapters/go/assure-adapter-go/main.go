package main

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
)

//go:embed reference.md
var reference []byte

type describe struct {
	Protocol    int                 `json:"protocol"`
	Languages   []string            `json:"languages"`
	Claims      []string            `json:"claims"`
	Patterns    map[string][]string `json:"patterns"`
	Objectives  map[string]any      `json:"objectives"`
	Reference   string              `json:"reference"`
	Campaign    bool                `json:"campaign,omitempty"`
	Sensitivity bool                `json:"sensitivity,omitempty"`
}

var description = describe{
	Protocol:    4,
	Reference:   "go",
	Campaign:    true,
	Sensitivity: true,
	Languages:   []string{"go"},
	Claims:      []string{"**/*.go"},
	Patterns: map[string][]string{
		"test":        {"**/*_test.go"},
		"fuzz_corpus": {"**/testdata/fuzz/**"},
		"config":      {"**/go.mod", "**/go.sum", "**/go.work", "**/go.work.sum"},
	},
	Objectives: map[string]any{
		"VER-TESTS-PASS":          map[string]any{"tool": "go test", "fast": true},
		"VER-MUTATION-CHANGED":    map[string]any{"tool": "gremlins", "operators": []string{"AOR", "ROR", "LCR"}},
		"VER-FAIL-ON-BASE":        map[string]any{"tool": "go test on the base commit"},
		"VER-ROBUST-FUZZ":         map[string]any{"tool": "go test fuzz seed corpus"},
		"VER-COVERAGE-RESOLUTION": map[string]any{"tool": "go test -cover"},
	},
}

var configFiles = map[string]bool{"go.mod": true, "go.sum": true, "go.work": true, "go.work.sum": true}

type file struct {
	Path     string `json:"path"`
	Language string `json:"language"`
	Role     string `json:"role"`
}

var generatedHeader = regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.$`)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: assure-adapter-go describe | reference | classify <path>... | run <objective> (--changed-from <ref> | --scope <file>) --out <dir> | campaign --scope <file> --budget <duration> --seed <n> --out <dir> --crashers <dir> [--coverage-cache <dir>] | tools --root <dir>")
		return 2
	}
	var out any
	switch args[0] {
	case "describe":
		out = description
	case "classify":
		files := []file{}
		for _, p := range args[1:] {
			role, claimed, err := classify(p)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "assure-adapter-go: %v\n", err)
				return 1
			}
			if claimed {
				files = append(files, file{Path: p, Language: "go", Role: role})
			}
		}
		out = map[string]any{"protocol": 0, "files": files}
	case "run":
		return runObjective(args[1:], stdout, stderr)
	case "campaign":
		return adapterkit.CampaignOp("assure-adapter-go", runCampaign, args[1:], stdout, stderr)
	case "tools":
		return toolsOp(args[1:], stdout, stderr)
	case "reference":
		if _, err := stdout.Write(reference); err != nil {
			_, _ = fmt.Fprintf(stderr, "assure-adapter-go: %v\n", err)
			return 1
		}
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "assure-adapter-go: unknown subcommand %q\n", args[0])
		return 2
	}
	if err := json.NewEncoder(stdout).Encode(out); err != nil {
		_, _ = fmt.Fprintf(stderr, "assure-adapter-go: %v\n", err)
		return 1
	}
	return 0
}

func globRole(p string) (string, bool) {
	segs := strings.Split(p, "/")
	for i := 0; i+1 < len(segs); i++ {
		if segs[i] == "testdata" && segs[i+1] == "fuzz" {
			return "fuzz_corpus", true
		}
	}
	base := path.Base(p)
	switch {
	case strings.HasSuffix(base, "_test.go"):
		return "test", true
	case configFiles[base]:
		return "config", true
	case strings.HasSuffix(base, ".go"):
		return "source", true
	}
	return "", false
}

func classify(p string) (string, bool, error) {
	role, claimed := globRole(p)
	if !claimed || !strings.HasSuffix(p, ".go") {
		return role, claimed, nil
	}
	gen, err := hasGeneratedHeader(p)
	if err != nil {
		return "", false, err
	}
	if gen {
		return "generated", true, nil
	}
	return role, true, nil
}

func hasGeneratedHeader(p string) (bool, error) {
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || info.IsDir() {
		return false, err
	}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "package ") {
			return false, nil
		}
		if generatedHeader.MatchString(line) {
			return true, nil
		}
	}
	if err := sc.Err(); err != nil {
		return false, fmt.Errorf("%s: %w", p, err)
	}
	return false, nil
}
