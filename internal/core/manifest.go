package core

import (
	"errors"
	"fmt"
	"os"

	"github.com/hello-world-bfree/assure/internal/decode"
	"github.com/hello-world-bfree/assure/schemas"
)

const ManifestName = "assurance.yaml"

type Component struct {
	Glob   Glob
	Level  Level
	Formal bool
	Inputs bool
}

type Manifest struct {
	RepoRoot       string
	ConfigDir      string
	StateDir       string
	DefaultLevel   Level
	Languages      []string
	Components     []Component
	RequireFixTest bool
	Catalog        Catalog
	Warnings       []schemas.Violation

	matchPos *decode.Pos
}

var ErrNoManifest = errors.New("no " + ManifestName + " in this directory or any parent, and no user-level manifest for this repository's origin")

func LoadManifest(loc Location) (*Manifest, error) {
	data, err := os.ReadFile(loc.File)
	if err != nil {
		return nil, err
	}
	m, err := parseManifest(loc.File, data)
	if err != nil {
		return nil, err
	}
	m.RepoRoot, m.ConfigDir, m.StateDir = loc.RepoRoot, loc.ConfigDir, loc.StateDir
	m.Warnings = append(m.Warnings, loc.Warnings...)
	if loc.Kind == InRepo && m.matchPos != nil {
		m.Warnings = append(m.Warnings, schemas.Violation{
			Line: m.matchPos.Line, Column: m.matchPos.Column, Location: "/match", Keyword: "match",
			Message: "match: applies only to a user-level manifest and is ignored in a repository's own " + ManifestName,
		})
	}
	return m, nil
}

func parseManifest(file string, data []byte) (*Manifest, error) {
	doc, err := validated(schemas.Manifest, file, data)
	if err != nil {
		return nil, err
	}
	p := &problems{doc: doc}
	v := doc.Value.(map[string]any)
	m := &Manifest{DefaultLevel: Level(v["default_level"].(string))}
	for _, l := range v["languages"].([]any) {
		m.Languages = append(m.Languages, l.(string))
	}
	for i, c := range v["components"].([]any) {
		cm := c.(map[string]any)
		ptr := fmt.Sprintf("/components/%d", i)
		g, err := CompileGlob(cm["path"].(string))
		if err != nil {
			p.add(ptr+"/path", "glob", "%v", err)
		}
		comp := Component{Glob: g, Level: Level(cm["level"].(string))}
		_, comp.Formal = cm["formal"]
		_, comp.Inputs = cm["inputs"]
		m.Components = append(m.Components, comp)
	}
	m.RequireFixTest, _ = v["require_fix_test"].(bool)
	cat, err := LoadCatalog(v["catalog"].(string))
	if err != nil {
		p.add("/catalog", "catalog", "%v", err)
	}
	m.Catalog = cat
	if err := p.err(file); err != nil {
		return nil, err
	}
	m.Warnings = tieWarnings(m.Components, doc.Pos)
	if _, ok := v["match"]; ok {
		pos := doc.Pos["/match"]
		m.matchPos = &pos
	}
	return m, nil
}

func ParseManifest(file string, data []byte) (*Manifest, error) {
	return parseManifest(file, data)
}
