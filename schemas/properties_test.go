package schemas

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

type op struct {
	at  string
	key string
	del bool
	val any
}

type corruption struct {
	desc string
	ops  []op
	want string
}

type sample struct {
	doc any
	cs  []corruption
}

type rec struct{ cs []corruption }

func (r *rec) add(desc, want string, ops ...op) {
	r.cs = append(r.cs, corruption{desc: desc, ops: ops, want: want})
}

func (r *rec) root(vals ...any) {
	for _, v := range vals {
		r.add(fmt.Sprintf("root = %#v", v), "", op{val: v})
	}
}

func (r *rec) closed(ptr string) {
	r.add("unknown key at "+ptr, ptr, op{at: ptr, key: "zz_unknown", val: "x"})
}

func (r *rec) required(ptr string, keys ...string) {
	for _, k := range keys {
		r.add("drop "+ptr+"/"+k, ptr, op{at: ptr, key: k, del: true})
	}
}

func (r *rec) bad(ptr, key string, vals ...any) {
	for _, v := range vals {
		r.add(fmt.Sprintf("%s/%s = %#v", ptr, key, v), ptr+"/"+key, op{at: ptr, key: key, val: v})
	}
}

var (
	badLevel = []any{"E", "a", 1}
	badPath  = []any{"/abs", "a/../b", "..", `a\b`, "", 7}
	badObjID = []any{"ver-x", "VER", 7}
	badLang  = []any{"Go", "1go", 7}
	badEv    = []any{"Mutation", "a..b", 7}
	badText  = []any{"", 7}

	levelGen  = rapid.SampledFrom([]string{"A", "B", "C", "D"})
	pathGen   = rapid.StringMatching(`[a-z]{1,6}(/[a-z*]{1,6}){0,3}`)
	objIDGen  = rapid.StringMatching(`[A-Z]{2,5}(-[A-Z0-9]{1,6}){1,3}`)
	langGen   = rapid.StringMatching(`[a-z][a-z0-9_-]{0,8}`)
	evGen     = rapid.StringMatching(`[a-z][a-z0-9_]{0,6}(\.[a-z0-9_]{1,6}){0,2}`)
	textGen   = rapid.StringMatching(`[A-Za-z][A-Za-z0-9 ]{0,20}`)
	levelKeys = []string{"A", "B", "C", "D"}
	appliesTo = []string{"formal", "inputs", "fix"}
	operators = []string{"AOR", "ROR", "LCR", "ABS", "UOI"}
	badOps    = []any{"x", "AOR", []any{"SDL"}, []any{"AOR", "and-or"}, []any{"aor"}, []any{7}, []any{"ROR", "ROR"}}
)

func operatorList(t *rapid.T, label string, min int) []any {
	ops := rapid.SliceOfNDistinct(rapid.SampledFrom(operators), min, len(operators), rapid.ID[string]).Draw(t, label)
	out := make([]any, len(ops))
	for i, o := range ops {
		out[i] = o
	}
	return out
}

func levelSubset(t *rapid.T, label string, min int) []string {
	var out []string
	for _, l := range levelKeys {
		if rapid.Bool().Draw(t, label+l) {
			out = append(out, l)
		}
	}
	if len(out) < min {
		out = append(out, levelGen.Draw(t, label+"min"))
	}
	return out
}

func idx(i int) string { return strconv.Itoa(i) }

var manifestGen = rapid.Custom(func(t *rapid.T) sample {
	r := &rec{}
	doc := map[string]any{
		"version":       0,
		"catalog":       "v" + strconv.Itoa(rapid.IntRange(0, 9).Draw(t, "cat")),
		"default_level": levelGen.Draw(t, "dl"),
	}
	langs := rapid.SliceOfNDistinct(langGen, 1, 3, func(s string) string { return s }).Draw(t, "langs")
	la := make([]any, len(langs))
	for i, l := range langs {
		la[i] = l
		r.bad("/languages", idx(i), badLang...)
	}
	doc["languages"] = la
	r.root("x", 5, []any{})
	r.closed("")
	r.required("", "version", "catalog", "default_level", "languages", "components")
	r.bad("", "version", 1, "0")
	r.bad("", "catalog", "0", "vx", 0)
	r.bad("", "default_level", badLevel...)
	r.bad("", "languages", "x", []any{}, []any{langs[0], langs[0]})
	r.bad("", "components", "x", []any{"x"})
	r.add("removed key protected", "", op{key: "protected", val: []any{pathGen.Draw(t, "prot")}})
	r.add("removed key authority", "", op{key: "authority", val: rapid.SampledFrom([]string{"local", "ci"}).Draw(t, "authority")})
	r.add("removed key human_review", "", op{key: "human_review", val: map[string]any{levelGen.Draw(t, "hr"): "optional"}})
	r.add("removed key provenance", "", op{key: "provenance", val: rapid.Bool().Draw(t, "provenance")})
	comps := []any{}
	for i := range rapid.IntRange(0, 3).Draw(t, "ncomp") {
		p := "/components/" + idx(i)
		c := map[string]any{"path": pathGen.Draw(t, "path"), "level": levelGen.Draw(t, "lvl")}
		r.closed(p)
		r.required(p, "path", "level")
		r.bad(p, "path", badPath...)
		r.bad(p, "level", badLevel...)
		r.bad("/components", idx(i), "x")
		r.bad(p, "formal", "x", map[string]any{"model": "m", "challenge": "c", "link": "lean"})
		r.add("dst block at "+p, p, op{at: p, key: "dst", val: map[string]any{"harness": pathGen.Draw(t, "h")}})
		if rapid.Bool().Draw(t, "formal") {
			c["formal"] = map[string]any{"model": pathGen.Draw(t, "m"), "challenge": pathGen.Draw(t, "ch"), "link": rapid.SampledFrom([]string{"drt", "conformance", "none"}).Draw(t, "link")}
			fp := p + "/formal"
			r.closed(fp)
			r.required(fp, "model", "challenge", "link")
			r.bad(fp, "model", badPath...)
			r.bad(fp, "challenge", badPath...)
			r.bad(fp, "link", "lean", 1)
		}
		comps = append(comps, c)
	}
	doc["components"] = comps
	return sample{doc, r.cs}
})

var catalogGen = rapid.Custom(func(t *rapid.T) sample {
	r := &rec{}
	r.root("x", map[string]any{}, []any{})
	var objs []any
	for i := range rapid.IntRange(1, 3).Draw(t, "nobj") {
		p := "/" + idx(i)
		o := map[string]any{
			"id":       objIDGen.Draw(t, "id"),
			"title":    textGen.Draw(t, "title"),
			"source":   []any{textGen.Draw(t, "src")},
			"evidence": evGen.Draw(t, "ev"),
		}
		levels := map[string]any{}
		for _, l := range levelSubset(t, "lv", 1) {
			levels[l] = rapid.SampledFrom([]string{"required", "advisory"}).Draw(t, "st")
			r.bad(p+"/levels", l, "mandatory", 1)
		}
		o["levels"] = levels
		r.bad("", idx(i), "x")
		r.closed(p)
		r.required(p, "id", "title", "source", "levels", "evidence")
		r.bad(p, "id", badObjID...)
		r.bad(p, "title", badText...)
		r.bad(p, "source", "x", []any{}, []any{""}, []any{7})
		r.bad(p, "levels", "x", map[string]any{}, map[string]any{"E": "required"}, map[string]any{"A": "mandatory"})
		r.bad(p, "evidence", badEv...)
		r.add("independence at "+p, p, op{at: p, key: "independence", val: map[string]any{levelGen.Draw(t, "ind level"): "tier1"}})
		r.bad(p, "threshold", "x", map[string]any{"E": 1}, map[string]any{"A": 101}, map[string]any{"A": -1}, map[string]any{"A": "80"})
		r.bad(p, "implementations", "x", map[string]any{"Go": "t"}, map[string]any{"go": ""}, map[string]any{"go": 7})
		r.bad(p, "alternative_for", badObjID...)
		r.bad(p, "applies_to", "dst", 1, rapid.StringMatching(`[ -~]{0,12}`).Filter(func(s string) bool {
			return !slices.Contains(appliesTo, s)
		}).Draw(t, "bad applies"))
		if rapid.Bool().Draw(t, "thr") {
			thr := map[string]any{}
			for _, l := range levelSubset(t, "thr", 1) {
				thr[l] = rapid.IntRange(0, 100).Draw(t, "pct")
			}
			o["threshold"] = thr
		}
		if rapid.Bool().Draw(t, "impl") {
			o["implementations"] = map[string]any{langGen.Draw(t, "lang"): textGen.Draw(t, "tool")}
		}
		if rapid.Bool().Draw(t, "alt") {
			o["alternative_for"] = objIDGen.Draw(t, "alt")
		}
		if rapid.Bool().Draw(t, "applies") {
			o["applies_to"] = rapid.SampledFrom(appliesTo).Draw(t, "applies")
		}
		r.bad(p, "required_operators", append([]any{[]any{}}, badOps...)...)
		if rapid.Bool().Draw(t, "hasops") {
			o["required_operators"] = operatorList(t, "required_operators", 1)
		}
		objs = append(objs, o)
	}
	return sample{objs, r.cs}
})

var waiversGen = rapid.Custom(func(t *rapid.T) sample {
	r := &rec{}
	r.root("x", map[string]any{})
	var ws []any
	for i := range rapid.IntRange(1, 3).Draw(t, "nw") {
		p := "/" + idx(i)
		ws = append(ws, map[string]any{
			"objective": objIDGen.Draw(t, "obj"),
			"scope":     pathGen.Draw(t, "scope"),
			"rationale": rapid.StringMatching(`[A-Za-z][A-Za-z ]{19,50}`).Draw(t, "why"),
			"approver":  rapid.StringMatching(`@?[a-z][a-z0-9]{2,10}`).Draw(t, "who"),
			"expires": fmt.Sprintf("%04d-%02d-%02d",
				rapid.IntRange(2000, 2099).Draw(t, "y"), rapid.IntRange(1, 12).Draw(t, "m"), rapid.IntRange(1, 28).Draw(t, "d")),
		})
		r.bad("", idx(i), "x")
		r.closed(p)
		r.required(p, "objective", "scope", "rationale", "approver", "expires")
		r.bad(p, "objective", badObjID...)
		r.bad(p, "scope", badPath...)
		r.bad(p, "rationale", "short", 7)
		r.bad(p, "approver", "TODO", "has space", "-lead", 7)
		r.bad(p, "expires", "2026-02-30", "2026-1-1", 20261231)
	}
	return sample{ws, r.cs}
})

var describeGen = rapid.Custom(func(t *rapid.T) sample {
	r := &rec{}
	langs := rapid.SliceOfNDistinct(langGen, 1, 3, func(s string) string { return s }).Draw(t, "langs")
	la := make([]any, len(langs))
	for i, l := range langs {
		la[i] = l
		r.bad("/languages", idx(i), badLang...)
	}
	patterns := map[string]any{}
	for _, k := range []string{"test", "generated", "fuzz_corpus", "config"} {
		if rapid.Bool().Draw(t, k) {
			patterns[k] = []any{pathGen.Draw(t, k+"glob")}
		}
	}
	objectives := map[string]any{}
	for range rapid.IntRange(0, 2).Draw(t, "nobj") {
		entry := map[string]any{"tool": textGen.Draw(t, "tool")}
		if rapid.Bool().Draw(t, "hasfast") {
			entry["fast"] = rapid.Bool().Draw(t, "fast")
		}
		if rapid.Bool().Draw(t, "hasops") {
			entry["operators"] = operatorList(t, "operators", 0)
		}
		oid := objIDGen.Draw(t, "oid")
		objectives[oid] = entry
		r.bad("/objectives/"+oid, "operators", badOps...)
	}
	claims := []any{}
	for i := range rapid.IntRange(1, 2).Draw(t, "nclaims") {
		claims = append(claims, pathGen.Draw(t, "claim"))
		r.bad("/claims", idx(i), badPath...)
	}
	doc := map[string]any{"protocol": 4, "languages": la, "claims": claims, "patterns": patterns, "objectives": objectives}
	if rapid.Bool().Draw(t, "hasref") {
		doc["reference"] = rapid.SampledFrom(langs).Draw(t, "ref")
	}
	if rapid.Bool().Draw(t, "campaign") {
		doc["campaign"] = true
		if rapid.Bool().Draw(t, "sensitivity") {
			doc["sensitivity"] = true
			r.required("", "campaign")
		}
	} else {
		r.add("sensitivity without campaign", "", op{key: "sensitivity", val: true})
	}
	r.bad("", "sensitivity", false, "true", 1)
	r.bad("", "reference", badLang...)
	r.bad("", "campaign", false, "true", 1)
	r.root("x", []any{})
	r.closed("")
	r.required("", "protocol", "languages", "claims", "patterns", "objectives")
	r.bad("", "claims", "x", []any{})
	r.bad("", "protocol", 0, 1, 2, 3, 5, "4")
	r.bad("", "languages", "x", []any{}, []any{langs[0], langs[0]})
	r.bad("", "patterns", "x", map[string]any{"source": []any{}}, map[string]any{"test": "x"}, map[string]any{"test": []any{"/abs"}})
	r.bad("", "objectives", "x", map[string]any{"ver-x": map[string]any{"tool": "t"}}, map[string]any{"VER-X": "x"},
		map[string]any{"VER-X": map[string]any{}}, map[string]any{"VER-X": map[string]any{"tool": ""}},
		map[string]any{"VER-X": map[string]any{"tool": "t", "zz": 1}},
		map[string]any{"VER-X": map[string]any{"tool": "t", "fast": "yes"}},
		map[string]any{"VER-X": map[string]any{"tool": "t", "operators": "LCR"}},
		map[string]any{"VER-X": map[string]any{"tool": "t", "operators": []any{"LCR", "LCR"}}},
		map[string]any{"VER-X": map[string]any{"tool": "t", "operators": []any{"and-or"}}})
	return sample{doc, r.cs}
})

var classifyGen = rapid.Custom(func(t *rapid.T) sample {
	r := &rec{}
	var files []any
	for i := range rapid.IntRange(0, 3).Draw(t, "nf") {
		p := "/files/" + idx(i)
		files = append(files, map[string]any{
			"path":     pathGen.Draw(t, "path"),
			"language": langGen.Draw(t, "lang"),
			"role":     rapid.SampledFrom([]string{"source", "test", "generated", "fuzz_corpus", "config"}).Draw(t, "role"),
		})
		r.closed(p)
		r.required(p, "path", "language", "role")
		r.bad(p, "path", badPath...)
		r.bad(p, "language", badLang...)
		r.bad(p, "role", "src", 1)
	}
	if files == nil {
		files = []any{}
	}
	doc := map[string]any{"protocol": 0, "files": files}
	r.root("x", []any{})
	r.closed("")
	r.required("", "protocol", "files")
	r.bad("", "protocol", 1, -1, "0")
	r.bad("", "files", "x", []any{"x"})
	return sample{doc, r.cs}
})

var runGen = rapid.Custom(func(t *rapid.T) sample {
	r := &rec{}
	tv := map[string]any{}
	for range rapid.IntRange(1, 3).Draw(t, "ntv") {
		tv[langGen.Draw(t, "tool")] = textGen.Draw(t, "ver")
	}
	doc := map[string]any{"protocol": 2, "evidence": []any{}, "tool_versions": tv, "pinned_by": pinsOf(t, tv)}
	if env := environmentOf(t, r); env != nil {
		doc["environment"] = env
		r.bad("", "evidence", []any{map[string]any{"type": "test.junit", "path": "junit.xml"}})
		if rapid.Bool().Draw(t, "notools") {
			doc["tool_versions"], doc["pinned_by"] = map[string]any{}, map[string]any{}
		}
	} else {
		ev := []any{}
		for i := range rapid.IntRange(0, 3).Draw(t, "ne") {
			p := "/evidence/" + idx(i)
			ev = append(ev, map[string]any{"type": evGen.Draw(t, "type"), "path": pathGen.Draw(t, "path")})
			r.closed(p)
			r.required(p, "type", "path")
			r.bad(p, "type", badEv...)
			r.bad(p, "path", badPath...)
		}
		doc["evidence"] = ev
		r.bad("", "tool_versions", map[string]any{})
	}
	if u := untrackedOf(t, doc["pinned_by"].(map[string]any)); u != nil {
		doc["untracked"] = u
	}
	r.bad("", "untracked", "x", []any{}, []any{"gremlins", "gremlins"}, []any{7}, []any{""})
	r.root("x", []any{})
	r.closed("")
	r.required("", "protocol", "evidence", "tool_versions", "pinned_by")
	r.bad("", "protocol", badProtocolV2...)
	r.bad("", "evidence", "x", []any{"x"})
	r.bad("", "tool_versions", "x", map[string]any{"go": ""}, map[string]any{"go": 7})
	r.bad("", "pinned_by", "x", map[string]any{"go": ""}, map[string]any{"go": 7})
	return sample{doc, r.cs}
})

var badProtocolV2 = []any{0, 1, 3, "2"}

func untrackedOf(t *rapid.T, pins map[string]any) []any {
	if len(pins) == 0 || !rapid.Bool().Draw(t, "has untracked") {
		return nil
	}
	var out []any
	for _, tool := range slices.Sorted(maps.Keys(pins)) {
		if rapid.Bool().Draw(t, "untracked "+tool) {
			out = append(out, tool)
		}
	}
	if out == nil {
		out = []any{slices.Sorted(maps.Keys(pins))[0]}
	}
	return out
}

func pinsOf(t *rapid.T, tv map[string]any) map[string]any {
	pins := map[string]any{}
	for _, tool := range slices.Sorted(maps.Keys(tv)) {
		if rapid.Bool().Draw(t, "pinned "+tool) {
			pins[tool] = rapid.SampledFrom([]string{"mise.toml", ".tool-versions", "go.mod", "default"}).Draw(t, "pin")
		}
	}
	return pins
}

func environmentOf(t *rapid.T, r *rec) map[string]any {
	r.bad("", "environment", "x", map[string]any{}, map[string]any{"message": ""}, map[string]any{"message": 7}, map[string]any{"message": "m", "zz": 1})
	if !rapid.Bool().Draw(t, "environment") {
		return nil
	}
	r.closed("/environment")
	r.required("/environment", "message")
	return map[string]any{"message": textGen.Draw(t, "environment message")}
}

var toolsGen = rapid.Custom(func(t *rapid.T) sample {
	r := &rec{}
	tools := []any{}
	entry := func() map[string]any {
		e := map[string]any{
			"name":      langGen.Draw(t, "name"),
			"pinned_by": rapid.SampledFrom([]string{"mise.toml", ".tool-versions", "default"}).Draw(t, "pinned_by"),
			"install":   rapid.StringMatching(`[a-z][a-z0-9 @./:-]{0,40}`).Draw(t, "install"),
		}
		if rapid.Bool().Draw(t, "installed") {
			e["version"] = rapid.StringMatching(`[0-9]{1,2}\.[0-9]{1,2}\.[0-9]{1,2}`).Draw(t, "version")
		}
		if rapid.Bool().Draw(t, "untracked") {
			e["untracked"] = true
		}
		return e
	}
	doc := map[string]any{"protocol": 2}
	if env := environmentOf(t, r); env != nil {
		doc["environment"] = env
		r.bad("", "tools", []any{entry()})
	} else {
		for i := range rapid.IntRange(0, 3).Draw(t, "ntools") {
			p := "/tools/" + idx(i)
			tools = append(tools, entry())
			r.closed(p)
			r.required(p, "name", "pinned_by", "install")
			r.bad(p, "name", badText...)
			r.bad(p, "version", badText...)
			r.bad(p, "pinned_by", badText...)
			r.bad(p, "install", "", "go install x\nrm -rf /", "a\rb", 7)
			r.bad(p, "untracked", false, "true", 1)
			r.bad("/tools", idx(i), "x")
		}
	}
	doc["tools"] = tools
	r.root("x", []any{})
	r.closed("")
	r.required("", "protocol", "tools")
	r.bad("", "protocol", badProtocolV2...)
	r.bad("", "tools", "x", map[string]any{})
	return sample{doc, r.cs}
})

var cacheGen = rapid.Custom(func(t *rapid.T) sample {
	r := &rec{}
	adapters := map[string]any{}
	for _, lang := range rapid.SliceOfNDistinct(langGen, 0, 2, func(s string) string { return s }).Draw(t, "langs") {
		p := "/adapters/" + lang
		d := describeGen.Draw(t, "describe")
		adapters[lang] = map[string]any{"path": "/bin/assure-adapter-" + lang, "sha256": rapid.StringMatching(`[0-9a-f]{64}`).Draw(t, "sha"), "describe": d.doc}
		r.closed(p)
		r.required(p, "path", "sha256", "describe")
		r.bad("/adapters", lang, "x")
		r.bad(p, "path", badText...)
		r.bad(p, "sha256", strings.Repeat("A", 64), strings.Repeat("a", 63), 7)
		for _, c := range d.cs {
			ops := make([]op, len(c.ops))
			for i, o := range c.ops {
				if o.at == "" && o.key == "" {
					ops[i] = op{at: p, key: "describe", val: o.val}
				} else {
					ops[i] = op{at: p + "/describe" + o.at, key: o.key, del: o.del, val: o.val}
				}
			}
			r.add("describe: "+c.desc, p+"/describe"+c.want, ops...)
		}
	}
	doc := map[string]any{"version": 0, "adapters": adapters}
	r.root("x", []any{})
	r.closed("")
	r.required("", "version", "adapters")
	r.bad("", "version", 1, "0")
	r.bad("", "adapters", "x", map[string]any{"Go": map[string]any{}})
	return sample{doc, r.cs}
})

var scopeGen = rapid.Custom(func(t *rapid.T) sample {
	r := &rec{}
	n := rapid.IntRange(1, 4).Draw(t, "nentries")
	doc := make([]any, n)
	for i := range n {
		p := "/" + idx(i)
		e := map[string]any{"path": pathGen.Draw(t, "path")}
		r.bad("", idx(i), "x", []any{})
		r.closed(p)
		r.required(p, "path")
		r.bad(p, "path", badPath...)
		r.bad(p, "ranges", "x", []any{}, map[string]any{})
		if rapid.Bool().Draw(t, "ranged") {
			rs := make([]any, rapid.IntRange(1, 3).Draw(t, "nranges"))
			for j := range rs {
				start := rapid.IntRange(1, 5000).Draw(t, "start")
				end := start + rapid.IntRange(0, 200).Draw(t, "span")
				rs[j] = []any{start, end}
				rp := p + "/ranges"
				r.bad(rp, idx(j), "x", 7, []any{}, []any{start}, []any{start, end, end})
				r.bad(rp+"/"+idx(j), "0", 0, -1, 1.5, "1", nil)
				r.bad(rp+"/"+idx(j), "1", 0, -1, 1.5, "1", nil)
			}
			e["ranges"] = rs
		}
		doc[i] = e
	}
	r.root("x", 5, map[string]any{"path": "a"}, []any{})
	return sample{doc, r.cs}
})

var stopStateGen = rapid.Custom(func(t *rapid.T) sample {
	r := &rec{}
	fps := rapid.SliceOfNDistinct(rapid.StringMatching(`[0-9a-f]{64}`), 1, 32, rapid.ID[string]).Draw(t, "fingerprints")
	entries := make([]any, len(fps))
	for i, f := range fps {
		entries[i] = map[string]any{"fingerprint": f, "blocks": rapid.IntRange(1, 3).Draw(t, "fp blocks")}
	}
	tooMany := make([]any, 33)
	for i := range tooMany {
		tooMany[i] = map[string]any{"fingerprint": fmt.Sprintf("%064x", i), "blocks": 1}
	}
	doc := map[string]any{"version": 1, "blocks": rapid.IntRange(0, 10).Draw(t, "blocks"), "fingerprints": entries}
	r.root("x", []any{})
	r.closed("")
	r.required("", "version", "blocks")
	r.bad("", "version", 0, 2, "1")
	r.bad("", "blocks", -1, 1.5, "1")
	r.bad("", "fingerprints", "x", tooMany)
	r.bad("/fingerprints", "0", "x")
	r.closed("/fingerprints/0")
	r.required("/fingerprints/0", "fingerprint", "blocks")
	r.bad("/fingerprints/0", "fingerprint", 7, fps[0][:63], fps[0][:63]+"G")
	r.bad("/fingerprints/0", "blocks", 0, 4, 1.5)
	return sample{doc, r.cs}
})

var shaGen = rapid.OneOf(rapid.StringMatching(`[0-9a-f]{40}`), rapid.StringMatching(`[0-9a-f]{64}`))

var badSHA = []any{"7330276", strings.Repeat("A", 40), strings.Repeat("a", 41), 7}

func waiverEntry(t *rapid.T, r *rec, p string) map[string]any {
	r.closed(p)
	r.bad(p, "expires", "2026-02-30")
	return map[string]any{
		"objective": objIDGen.Draw(t, "wobj"),
		"scope":     pathGen.Draw(t, "wscope"),
		"rationale": rapid.StringMatching(`[A-Za-z][A-Za-z ]{19,30}`).Draw(t, "why"),
		"approver":  rapid.StringMatching(`@?[a-z][a-z0-9]{2,10}`).Draw(t, "who"),
		"expires":   "2026-12-31",
	}
}

var reportGen = rapid.Custom(func(t *rapid.T) sample {
	r := &rec{}
	tv := map[string]any{}
	pins := map[string]any{}
	untracked := map[string]any{}
	for _, lang := range rapid.SliceOfNDistinct(langGen, 0, 2, func(s string) string { return s }).Draw(t, "langs") {
		tv[lang] = map[string]any{textGen.Draw(t, "tool"): textGen.Draw(t, "ver")}
		pins[lang] = pinsOf(t, tv[lang].(map[string]any))
		if u := untrackedOf(t, pins[lang].(map[string]any)); u != nil {
			untracked[lang] = u
		}
		r.bad("/tool_versions", lang, "x", map[string]any{"go": ""}, map[string]any{"go": 7})
		r.bad("/pinned_by", lang, "x", map[string]any{"go": ""}, map[string]any{"go": 7})
	}
	r.bad("/untracked_pins", "go", "x", []any{}, []any{7}, []any{""}, []any{"gremlins", "gremlins"})
	probs := []any{}
	for i := range rapid.IntRange(0, 2).Draw(t, "np") {
		probs = append(probs, textGen.Draw(t, "problem"))
		r.bad("/problems", idx(i), badText...)
	}
	expired := []any{}
	for i := range rapid.IntRange(0, 2).Draw(t, "ne") {
		expired = append(expired, waiverEntry(t, r, "/expired_waivers/"+idx(i)))
	}
	objs := []any{}
	for i := range rapid.IntRange(0, 3).Draw(t, "no") {
		p := "/objectives/" + idx(i)
		ws := []any{}
		for j := range rapid.IntRange(0, 1).Draw(t, "nw") {
			ws = append(ws, waiverEntry(t, r, p+"/waivers/"+idx(j)))
		}
		o := map[string]any{
			"objective": objIDGen.Draw(t, "oid"),
			"status":    rapid.SampledFrom([]string{"pass", "fail", "advisory-fail", "waived"}).Draw(t, "status"),
			"details":   []any{textGen.Draw(t, "detail")},
			"waivers":   ws,
		}
		if rapid.Bool().Draw(t, "haslang") {
			o["language"] = langGen.Draw(t, "lang")
		}
		objs = append(objs, o)
		r.closed(p)
		r.required(p, "objective", "status", "details", "waivers")
		r.bad(p, "objective", badObjID...)
		r.bad(p, "language", badLang...)
		r.bad(p, "status", "skipped", 1)
		r.bad(p, "details", "x", []any{7})
		r.bad(p, "waivers", "x", []any{"x"})
		for _, k := range []string{"baselined", "under_threshold"} {
			r.add("objective entry carries a retired "+k+" count", p, op{at: p, key: k, val: 0})
		}
	}
	doc := map[string]any{
		"version":         0,
		"commit":          shaGen.Draw(t, "commit"),
		"changed_from":    map[string]any{"ref": textGen.Draw(t, "ref"), "sha": shaGen.Draw(t, "base")},
		"date":            "2026-09-27",
		"catalog":         "v" + strconv.Itoa(rapid.IntRange(0, 9).Draw(t, "cat")),
		"untracked_pins":  untracked,
		"changed_files":   rapid.IntRange(0, 50).Draw(t, "changed"),
		"tool_versions":   tv,
		"pinned_by":       pins,
		"problems":        probs,
		"expired_waivers": expired,
		"objectives":      objs,
	}
	r.root("x", []any{})
	r.closed("")
	r.add("report carries a retired removable_baseline list", "", op{key: "removable_baseline", val: []any{}})
	r.add("report carries the removed authority field", "", op{key: "authority", val: rapid.SampledFrom([]string{"local", "ci"}).Draw(t, "authority")})
	r.required("", "version", "commit", "changed_from", "date", "catalog", "untracked_pins", "changed_files", "tool_versions", "pinned_by", "problems", "expired_waivers", "objectives")
	r.bad("", "untracked_pins", "x", []any{})
	r.bad("", "version", 1, "0")
	r.bad("", "commit", badSHA...)
	r.closed("/changed_from")
	r.required("/changed_from", "ref", "sha")
	r.bad("/changed_from", "ref", badText...)
	r.bad("/changed_from", "sha", badSHA...)
	r.bad("", "changed_from", "x")
	r.bad("", "date", "2026-02-30", 20260927)
	r.bad("", "catalog", "0", "vx", 0)
	r.bad("", "changed_files", -1, 1.5, "1")
	r.bad("", "tool_versions", "x")
	r.bad("", "pinned_by", "x")
	r.bad("", "problems", "x")
	r.bad("", "expired_waivers", "x", []any{"x"})
	r.bad("", "objectives", "x", []any{"x"})
	return sample{doc, r.cs}
})

var (
	findingKinds = []string{"surviving-mutant", "uncovered", "missing-fuzz", "tests-failing", "crasher", "sensitivity"}
	badFindingID = []any{"0123456789ABCDEF", "0123456789abcde", "0123456789abcdef0", "0123456789abcdef-0", "0123456789abcdef-", 7}
)

func findingOf(t *rapid.T, r *rec, p string) map[string]any {
	kind := rapid.SampledFrom(findingKinds).Draw(t, "kind")
	f := map[string]any{
		"id":       rapid.StringMatching(`[0-9a-f]{16}(-[1-9][0-9]{0,2})?`).Draw(t, "id"),
		"kind":     kind,
		"language": langGen.Draw(t, "lang"),
		"detail":   textGen.Draw(t, "detail"),
	}
	r.closed(p)
	r.required(p, "id", "kind", "language", "detail")
	r.bad(p, "id", badFindingID...)
	r.bad(p, "kind", "flaky", 1)
	r.bad(p, "language", badLang...)
	r.bad(p, "detail", badText...)
	r.bad(p, "path", badPath...)
	r.bad(p, "line", 0, 1.5, "1")
	r.bad(p, "level", badLevel...)
	for _, k := range []string{"target", "reproduce", "input_file"} {
		r.bad(p, k, badText...)
		if kind != "crasher" && (k != "target" || kind != "sensitivity") {
			r.bad(p, k, textGen.Draw(t, "stray "+k))
		}
	}
	r.bad(p, "sensitivity", "x", map[string]any{})
	if kind != "sensitivity" {
		r.bad(p, "sensitivity", sensitivityOf(t, &rec{}, ""))
		r.add(kind+" relabelled sensitivity lacks its object", p, op{at: p, key: "kind", val: "sensitivity"})
	}
	switch kind {
	case "sensitivity":
		f["path"], f["target"], f["sensitivity"] = pathGen.Draw(t, "path"), textGen.Draw(t, "target"), sensitivityOf(t, r, p+"/sensitivity")
		r.required(p, "path", "target", "sensitivity")
		r.bad(p, "line", rapid.IntRange(1, 5000).Draw(t, "stray line"))
		r.bad(p, "level", levelGen.Draw(t, "stray level"))
		r.add("sensitivity relabelled keeps its object", p, op{at: p, key: "kind", val: rapid.SampledFrom(findingKinds[:5]).Draw(t, "relabel")})
	case "crasher":
		f["path"], f["target"], f["reproduce"] = pathGen.Draw(t, "path"), textGen.Draw(t, "target"), textGen.Draw(t, "reproduce")
		if rapid.Bool().Draw(t, "has input_file") {
			f["input_file"] = textGen.Draw(t, "input_file")
		}
		r.required(p, "path", "target", "reproduce")
		r.bad(p, "line", rapid.IntRange(1, 5000).Draw(t, "stray line"))
		r.bad(p, "level", levelGen.Draw(t, "stray level"))
		r.add("crasher relabelled keeps its target", p, op{at: p, key: "kind", val: rapid.SampledFrom(findingKinds[:4]).Draw(t, "relabel")})
	case "surviving-mutant", "uncovered":
		f["path"], f["line"], f["level"] = pathGen.Draw(t, "path"), rapid.IntRange(1, 5000).Draw(t, "line"), levelGen.Draw(t, "level")
		r.required(p, "path", "line", "level")
		r.add(kind+" relabelled tests-failing keeps its location", p, op{at: p, key: "kind", val: "tests-failing"})
		r.add(kind+" relabelled missing-fuzz keeps its line", p, op{at: p, key: "kind", val: "missing-fuzz"})
	case "missing-fuzz":
		f["path"], f["level"] = pathGen.Draw(t, "path"), levelGen.Draw(t, "level")
		r.required(p, "path", "level")
		r.add("missing-fuzz carries a line", p+"/line", op{at: p, key: "line", val: rapid.IntRange(1, 5000).Draw(t, "stray line")})
		r.add("missing-fuzz relabelled "+kind+" lacks a line", p, op{at: p, key: "kind", val: rapid.SampledFrom(findingKinds[:2]).Draw(t, "relabel")})
	case "tests-failing":
		r.add("tests-failing carries a path", p+"/path", op{at: p, key: "path", val: pathGen.Draw(t, "stray path")})
		r.add("tests-failing carries a line", p+"/line", op{at: p, key: "line", val: rapid.IntRange(1, 5000).Draw(t, "stray line")})
		r.add("tests-failing carries a level", p+"/level", op{at: p, key: "level", val: levelGen.Draw(t, "stray level")})
		r.add("tests-failing relabelled has no location", p, op{at: p, key: "kind", val: rapid.SampledFrom(findingKinds[:3]).Draw(t, "relabel")})
	}
	return f
}

func scoreOf(t *rapid.T, r *rec, p string) map[string]any {
	total := rapid.IntRange(1, 500).Draw(t, "total")
	detected := rapid.IntRange(0, total).Draw(t, "detected")
	r.closed(p)
	r.required(p, "language", "level", "detected", "total", "percent", "threshold", "advisory")
	r.bad(p, "language", badLang...)
	r.bad(p, "level", badLevel...)
	r.bad(p, "detected", -1, 1.5, "1")
	r.bad(p, "total", 0, -1, 1.5, "1")
	r.bad(p, "percent", -0.5, 100.5, "50")
	r.bad(p, "threshold", -1, 101, "80")
	r.bad(p, "advisory", false, "true", 1)
	return map[string]any{
		"language":  langGen.Draw(t, "lang"),
		"level":     levelGen.Draw(t, "level"),
		"detected":  detected,
		"total":     total,
		"percent":   float64(detected) * 100 / float64(total),
		"threshold": rapid.IntRange(0, 100).Draw(t, "threshold"),
		"advisory":  true,
	}
}

var auditFindingsGen = rapid.Custom(func(t *rapid.T) sample {
	r := &rec{}
	tv := map[string]any{}
	for _, lang := range rapid.SliceOfNDistinct(langGen, 0, 2, rapid.ID[string]).Draw(t, "langs") {
		tv[lang] = map[string]any{textGen.Draw(t, "tool"): textGen.Draw(t, "ver")}
		r.bad("/tool_versions", lang, "x", map[string]any{"go": ""}, map[string]any{"go": 7})
	}
	scope := []any{}
	for i := range rapid.IntRange(1, 3).Draw(t, "nscope") {
		scope = append(scope, pathGen.Draw(t, "scope"))
		r.bad("/scope", idx(i), "", 7)
	}
	findings := []any{}
	for i := range rapid.IntRange(0, 6).Draw(t, "nfindings") {
		findings = append(findings, findingOf(t, r, "/findings/"+idx(i)))
		r.bad("/findings", idx(i), "x")
	}
	scores := []any{}
	for i := range rapid.IntRange(0, 3).Draw(t, "nscores") {
		scores = append(scores, scoreOf(t, r, "/scores/"+idx(i)))
		r.bad("/scores", idx(i), "x")
	}
	unaudited := []any{}
	for i := range rapid.IntRange(0, 2).Draw(t, "nunaudited") {
		p := "/unaudited/" + idx(i)
		unaudited = append(unaudited, map[string]any{"language": langGen.Draw(t, "ulang"), "message": textGen.Draw(t, "umsg")})
		r.closed(p)
		r.required(p, "language", "message")
		r.bad(p, "language", badLang...)
		r.bad(p, "message", badText...)
		r.bad("/unaudited", idx(i), "x")
	}
	doc := map[string]any{
		"version":       0,
		"commit":        shaGen.Draw(t, "commit"),
		"dirty":         rapid.Bool().Draw(t, "dirty"),
		"scope":         scope,
		"tool_versions": tv,
		"findings":      findings,
		"scores":        scores,
		"unaudited":     unaudited,
	}
	if rapid.Bool().Draw(t, "from a campaign") {
		doc["campaign"] = findingsCampaignOf(t, r)
	}
	r.bad("", "campaign", "x", []any{})
	r.root("x", []any{})
	r.closed("")
	r.required("", "version", "commit", "dirty", "scope", "tool_versions", "findings", "scores", "unaudited")
	r.bad("", "version", 1, "0")
	r.bad("", "commit", badSHA...)
	r.bad("", "dirty", "false", 0)
	r.bad("", "scope", "x", []any{})
	r.bad("", "tool_versions", "x", map[string]any{"go": "x"})
	r.bad("", "findings", "x")
	r.bad("", "scores", "x")
	r.bad("", "unaudited", "x")
	return sample{doc, r.cs}
})

var generators = map[Kind]*rapid.Generator[sample]{
	AuditFindings:       auditFindingsGen,
	Report:              reportGen,
	StopState:           stopStateGen,
	AdapterCache:        cacheGen,
	AdapterScope:        scopeGen,
	Manifest:            manifestGen,
	Catalog:             catalogGen,
	Waivers:             waiversGen,
	AdapterDescribe:     describeGen,
	AdapterClassify:     classifyGen,
	AdapterRun:          runGen,
	AdapterTools:        toolsGen,
	AdapterCampaign:     campaignGen,
	ExpectedSensitivity: expectedSensitivityGen,
}

func deepCopy(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = deepCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deepCopy(e)
		}
		return out
	default:
		return v
	}
}

func apply(doc any, c corruption) any {
	doc = deepCopy(doc)
	for _, o := range c.ops {
		if o.at == "" && o.key == "" {
			doc = o.val
			continue
		}
		node := doc
		if o.at != "" {
			for tok := range strings.SplitSeq(o.at[1:], "/") {
				switch n := node.(type) {
				case map[string]any:
					node = n[tok]
				case []any:
					i, _ := strconv.Atoi(tok)
					node = n[i]
				}
			}
		}
		switch n := node.(type) {
		case map[string]any:
			if o.del {
				delete(n, o.key)
			} else {
				n[o.key] = o.val
			}
		case []any:
			i, _ := strconv.Atoi(o.key)
			n[i] = o.val
		}
	}
	return doc
}

func serialize(doc any) []byte {
	data, err := json.Marshal(doc)
	if err != nil {
		panic(err)
	}
	return data
}

func caughtAt(vs []Violation, want string) bool {
	for _, v := range vs {
		if v.Location == want || strings.HasPrefix(v.Location, want+"/") {
			return true
		}
	}
	return false
}

func checkSample(v validator, k Kind, s sample) []string {
	var problems []string
	vs, err := v.validate(k, serialize(s.doc))
	if err != nil || len(vs) > 0 {
		problems = append(problems, fmt.Sprintf("%s: generated valid document rejected: err=%v %v\n%s", k, err, vs, serialize(s.doc)))
	}
	for _, c := range s.cs {
		vs, err := v.validate(k, serialize(apply(s.doc, c)))
		if err != nil && c.want == "" {
			continue
		}
		if err != nil || !caughtAt(vs, c.want) {
			problems = append(problems, fmt.Sprintf("%s: corruption %q not caught at %q (err=%v, violations=%v)", k, c.desc, c.want, err, vs))
		}
	}
	return problems
}

func TestGeneratedDocumentsAndTheirCorruptions(t *testing.T) {
	v, err := compiled()
	if err != nil {
		t.Fatal(err)
	}
	for k, gen := range generators {
		t.Run(string(k), func(t *testing.T) {
			rapid.Check(t, func(t *rapid.T) {
				for _, p := range checkSample(v, k, gen.Draw(t, "sample")) {
					t.Fatal(p)
				}
			})
		})
	}
}
