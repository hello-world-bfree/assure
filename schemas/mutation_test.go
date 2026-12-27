package schemas

import (
	"encoding/json"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/hello-world-bfree/assure/internal/decode"
)

var constraintKeywords = []string{
	"type", "enum", "const", "pattern", "required", "additionalProperties", "minItems", "maxItems", "minLength",
	"minimum", "maximum", "exclusiveMinimum", "minProperties", "dependentRequired", "format", "not", "uniqueItems",
}

var equivalentMutants = map[string]string{
	"common.schema.json#/$defs/campaignTarget/allOf/1/then/if/required":         "it matters only to a sensitivity target without a status, which the outer required already rejects at the same location",
	"common.schema.json#/$defs/repoPath/type":                                   "not:{pattern} also rejects non-strings, because the inner pattern passes them vacuously",
	"audit-findings.schema.json#/properties/findings/items/allOf/0/if/required": "it matters only to a finding without a kind, which the outer required already rejects at the same location",
}

type site struct {
	file    string
	path    []string
	keyword string
}

func (s site) String() string {
	return s.file + "#/" + strings.Join(append(slices.Clone(s.path), s.keyword), "/")
}

func constraintSites(file string, node any, path []string) []site {
	obj, ok := node.(map[string]any)
	if !ok {
		return nil
	}
	var out []site
	for _, kw := range constraintKeywords {
		if _, ok := obj[kw]; ok {
			out = append(out, site{file, slices.Clone(path), kw})
		}
	}
	for _, kw := range []string{"properties", "patternProperties", "$defs"} {
		if m, ok := obj[kw].(map[string]any); ok {
			for name, sub := range m {
				if sub == false {
					out = append(out, site{file, append(slices.Clone(path), kw), name})
				}
				out = append(out, constraintSites(file, sub, append(slices.Clone(path), kw, name))...)
			}
		}
	}
	for _, kw := range []string{"items", "additionalProperties", "propertyNames", "not", "if", "then", "else"} {
		if obj[kw] == false && kw != "additionalProperties" {
			out = append(out, site{file, slices.Clone(path), kw})
		}
		out = append(out, constraintSites(file, obj[kw], append(slices.Clone(path), kw))...)
	}
	if subs, ok := obj["allOf"].([]any); ok {
		for i, sub := range subs {
			out = append(out, constraintSites(file, sub, append(slices.Clone(path), "allOf", strconv.Itoa(i)))...)
		}
	}
	return out
}

func mutate(src []byte, s site) []byte {
	var doc any
	if err := json.Unmarshal(src, &doc); err != nil {
		panic(err)
	}
	node := doc
	for _, tok := range s.path {
		if list, ok := node.([]any); ok {
			i, err := strconv.Atoi(tok)
			if err != nil {
				panic(err)
			}
			node = list[i]
			continue
		}
		node = node.(map[string]any)[tok]
	}
	delete(node.(map[string]any), s.keyword)
	out, err := json.Marshal(doc)
	if err != nil {
		panic(err)
	}
	return out
}

// probe is a generated document, or one corruption of it, decoded once for all mutants: decoding every
// document again for each mutant took most of this test's time.
type probe struct {
	doc  decode.Doc
	desc string
	want *string // where a violation must be; nil when the document is valid
}

func (p probe) missed(sch *jsonschema.Schema) bool {
	vs := violations(sch, p.doc, 0)
	if p.want == nil {
		return len(vs) > 0
	}
	return !caughtAt(vs, *p.want)
}

func probesOf(t *testing.T, k Kind, s sample) []probe {
	t.Helper()
	parse := decode.JSON
	if kinds[k].syntax == yamlDoc {
		parse = decode.YAML
	}
	doc, err := parse(serialize(s.doc))
	if err != nil {
		t.Fatalf("%s: generated valid document does not decode: %v", k, err)
	}
	out := []probe{{doc: doc, desc: "valid document"}}
	for _, c := range s.cs {
		doc, err := parse(serialize(apply(s.doc, c)))
		if err != nil && c.want == "" {
			continue
		}
		if err != nil {
			t.Fatalf("%s: corruption %q does not decode: %v", k, c.desc, err)
		}
		out = append(out, probe{doc: doc, desc: c.desc, want: &c.want})
	}
	return out
}

func generatedProbes(t *testing.T) map[Kind][]probe {
	t.Helper()
	v, err := compiled()
	if err != nil {
		t.Fatal(err)
	}
	out := map[Kind][]probe{}
	for k, gen := range generators {
		for seed := range 8 {
			out[k] = append(out[k], probesOf(t, k, gen.Example(seed))...)
		}
		for _, p := range out[k] {
			if p.missed(v[k]) {
				t.Fatalf("%s: %s: the unchanged schema already fails this probe, so it would kill every mutant", k, p.desc)
			}
		}
	}
	return out
}

var fileRef = regexp.MustCompile(`"\$ref":\s*"([^"#]+)`)

// kindsReaching lists the kinds whose schema is in file or refers to it, directly or not. Changing
// file cannot change what any other kind accepts.
func kindsReaching(srcs map[string][]byte, file string) map[Kind]bool {
	reaching := map[string]bool{file: true}
	for grown := true; grown; {
		grown = false
		for name, data := range srcs {
			for _, m := range fileRef.FindAllSubmatch(data, -1) {
				if reaching[string(m[1])] && !reaching[name] {
					reaching[name], grown = true, true
				}
			}
		}
	}
	out := map[Kind]bool{}
	for k, spec := range kinds {
		if reaching[path.Base(spec.url)] {
			out[k] = true
		}
	}
	return out
}

func killed(v validator, probes map[Kind][]probe, reaching map[Kind]bool) bool {
	if len(checkFixtures(os.DirFS("testdata"), v)) > 0 {
		return true
	}
	for k := range reaching {
		if slices.ContainsFunc(probes[k], func(p probe) bool { return p.missed(v[k]) }) {
			return true
		}
	}
	return false
}

func TestEveryConstraintIsLoadBearing(t *testing.T) {
	if testing.Short() {
		t.Skip("schema mutation run is slow")
	}
	srcs, err := embedded()
	if err != nil {
		t.Fatal(err)
	}
	var sites []site
	for file, data := range srcs {
		if strings.HasPrefix(file, "external/") {
			continue
		}
		var doc any
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		sites = append(sites, constraintSites(file, doc, nil)...)
	}
	sort.Slice(sites, func(i, j int) bool { return sites[i].String() < sites[j].String() })
	if len(sites) < 50 {
		t.Fatalf("found only %d constraint sites; the walker is missing schema structure", len(sites))
	}
	probes := generatedProbes(t)
	for _, s := range sites {
		mutant := make(map[string][]byte, len(srcs))
		maps.Copy(mutant, srcs)
		mutant[s.file] = mutate(srcs[s.file], s)
		v, err := compile(mutant)
		if err != nil {
			t.Errorf("mutant %s does not compile: %v", s, err)
			continue
		}
		survived := !killed(v, probes, kindsReaching(srcs, s.file))
		reason, equivalent := equivalentMutants[s.String()]
		switch {
		case survived && !equivalent:
			t.Errorf("deleting %s changes no test outcome: the constraint is untested", s)
		case !survived && equivalent:
			t.Errorf("%s is listed as equivalent (%s) but a test now catches its removal; drop the entry", s, reason)
		}
	}
}
