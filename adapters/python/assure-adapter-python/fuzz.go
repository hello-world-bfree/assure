package main

import (
	"encoding/xml"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
)

// fuzzFiles gives a source file's fuzz files that exist: test_<stem>_fuzz.py beside it, and the
// same name under the unit's tests/ mirroring its directory with a leading src/ removed.
func fuzzFiles(root, unit, src string) []string {
	return pairedFiles(root, unit, src, "test_"+strings.TrimSuffix(path.Base(src), ".py")+"_fuzz.py")
}

func pairedFiles(root, unit, src, name string) []string {
	abs := filepath.Join(root, filepath.FromSlash(src))
	dir, err := filepath.Rel(unit, filepath.Dir(abs))
	if err != nil {
		return nil
	}
	dir = filepath.ToSlash(dir)
	mirror := dir
	if dir == "src" {
		mirror = "."
	} else if rest, ok := strings.CutPrefix(dir, "src/"); ok {
		mirror = rest
	}
	var out []string
	for _, p := range []string{filepath.Join(filepath.Dir(abs), name), filepath.Join(unit, "tests", filepath.FromSlash(mirror), name)} {
		if adapterkit.Exists(p) {
			out = append(out, adapterkit.RelSlash(root, p))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func changedSources(c runContext, unit string) ([]string, error) {
	var out []string
	for _, f := range c.sel[unit] {
		role, _, err := classify(f)
		if err != nil {
			return nil, err
		}
		if role == "source" {
			out = append(out, f)
		}
	}
	return out, nil
}

func foldSuite(file string, cases []adapterkit.XMLCase) []adapterkit.XMLCase {
	instances := map[string][]adapterkit.XMLCase{}
	var names []string
	var out []adapterkit.XMLCase
	for _, c := range cases {
		if c.Name == collectionCase {
			out = append(out, c)
			continue
		}
		n := baseName(c.Name)
		if _, ok := instances[n]; !ok {
			names = append(names, n)
		}
		instances[n] = append(instances[n], c)
	}
	slices.Sort(names)
	for _, n := range names {
		out = append(out, foldInstances(n, file, instances[n], "property failed", "property errored"))
	}
	return out
}

func unitFuzz(c runContext, unit, tmp string, i int) ([]adapterkit.XMLFuzzSuite, string, error) {
	sources, err := changedSources(c, unit)
	if err != nil || len(sources) == 0 {
		return nil, "", err
	}
	if msg, err := discoveryRefusal(c.units[unit].python, c.top, unit); err != nil || msg != "" {
		return nil, msg, err
	}
	targets := map[string][]string{}
	var all []string
	for _, src := range sources {
		targets[src] = fuzzFiles(c.root, unit, src)
		all = append(all, targets[src]...)
	}
	byFile := map[string][]adapterkit.XMLCase{}
	if len(all) > 0 {
		slices.Sort(all)
		args := absFiles(c.root, slices.Compact(all))
		suites, _, err := c.pytest(unit, unit, filepath.Join(tmp, fmt.Sprintf("fuzz-%d.xml", i)), c.root, c.top, nil, args...)
		if err != nil {
			return nil, "", err
		}
		for _, s := range suites {
			byFile[s.Name] = foldSuite(s.Name, s.Cases)
		}
	}
	out := make([]adapterkit.XMLFuzzSuite, 0, len(sources))
	for _, src := range sources {
		s := adapterkit.XMLFuzzSuite{Name: src, Properties: []adapterkit.XMLProperty{{Name: "assure.source", Value: src}}, Cases: []adapterkit.XMLCase{}}
		for _, f := range targets[src] {
			s.Cases = append(s.Cases, byFile[f]...)
		}
		s.Tests = len(s.Cases)
		out = append(out, s)
	}
	return out, "", nil
}

func absFiles(root string, files []string) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, filepath.Join(root, filepath.FromSlash(f)))
	}
	return out
}

func runFuzz(c runContext) ([]evidence, string, error) {
	tmp, err := os.MkdirTemp("", "assure-fuzz-*")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	suites := adapterkit.XMLFuzzSuites{Suites: []adapterkit.XMLFuzzSuite{}}
	for i, unit := range slices.Sorted(maps.Keys(c.sel)) {
		s, msg, err := unitFuzz(c, unit, tmp, i)
		if err != nil || msg != "" {
			return nil, msg, err
		}
		suites.Suites = append(suites.Suites, s...)
	}
	data, err := xml.MarshalIndent(suites, "", "  ")
	if err != nil {
		return nil, "", err
	}
	if err := os.WriteFile(filepath.Join(c.out, "fuzz.xml"), append([]byte(xml.Header), data...), 0o644); err != nil {
		return nil, "", err
	}
	return []evidence{{Type: "fuzz.run", Path: "fuzz.xml"}}, "", nil
}
