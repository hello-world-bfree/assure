package core

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"

	"github.com/hello-world-bfree/assure/catalog"
	"github.com/hello-world-bfree/assure/schemas"
)

type Level string

var levels = []Level{"A", "B", "C", "D"}

func stricter(a, b Level) bool { return a < b }

type Objective struct {
	ID        string
	Title     string
	Evidence  string
	Levels    map[Level]string
	Threshold map[Level]float64
	AppliesTo string

	RequiredOperators []string
}

type Catalog struct {
	Version    string
	Objectives []Objective
}

func LoadCatalog(version string) (Catalog, error) {
	data, ok := catalog.Version(version)
	if !ok {
		return Catalog{}, fmt.Errorf("catalog %q is not embedded in this assure binary", version)
	}
	c, err := parseCatalog("catalog/"+version+"/objectives.yaml", data)
	c.Version = version
	return c, err
}

func parseCatalog(file string, data []byte) (Catalog, error) {
	doc, err := validated(schemas.Catalog, file, data)
	if err != nil {
		return Catalog{}, err
	}
	p := &problems{doc: doc}
	items := doc.Value.([]any)
	seen := map[string]bool{}
	for _, it := range items {
		seen[it.(map[string]any)["id"].(string)] = false
	}
	var c Catalog
	for i, it := range items {
		m := it.(map[string]any)
		ptr := fmt.Sprintf("/%d", i)
		o := Objective{ID: m["id"].(string), Title: m["title"].(string), Evidence: m["evidence"].(string), Levels: map[Level]string{}}
		if seen[o.ID] {
			p.add(ptr+"/id", "unique", "duplicate objective id %s", o.ID)
		}
		seen[o.ID] = true
		for l, s := range m["levels"].(map[string]any) {
			o.Levels[Level(l)] = s.(string)
		}
		perLevel, _ := m["threshold"].(map[string]any)
		for _, l := range sortedKeys(perLevel) {
			if _, ok := o.Levels[Level(l)]; !ok {
				p.add(ptr+"/threshold/"+l, "levels", "threshold names level %s, which %s does not apply at", l, o.ID)
			}
		}
		if alt, ok := m["alternative_for"].(string); ok {
			if _, exists := seen[alt]; !exists || alt == o.ID {
				p.add(ptr+"/alternative_for", "reference", "alternative_for %s names no other objective in this catalog", alt)
			}
		}
		if th, ok := m["threshold"].(map[string]any); ok {
			o.Threshold = map[Level]float64{}
			for l, v := range th {
				f, _ := v.(json.Number).Float64()
				o.Threshold[Level(l)] = f
			}
		}
		o.AppliesTo, _ = m["applies_to"].(string)
		ops, _ := m["required_operators"].([]any)
		for _, op := range ops {
			o.RequiredOperators = append(o.RequiredOperators, op.(string))
		}
		c.Objectives = append(c.Objectives, o)
	}
	return c, p.err(file)
}

func MissingOperators(required, declared []string) []string {
	var missing []string
	for _, r := range required {
		if !slices.Contains(declared, r) {
			missing = append(missing, r)
		}
	}
	return missing
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
