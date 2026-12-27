package schemas

import (
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"pgregory.net/rapid"
)

var seedGen = rapid.Map(rapid.OneOf(rapid.Uint64(), rapid.SampledFrom([]uint64{0, math.MaxUint64})), func(n uint64) string {
	return strconv.FormatUint(n, 10)
})

var badSeed = []any{"", "007", "-1", "1.5", "0x10", strings.Repeat("9", 21), 7}

var decimalGen = rapid.OneOf(
	rapid.StringMatching(`-?(0|[1-9][0-9]{0,30})(\.[0-9]{1,20})?([eE][+-]?[0-9]{1,3})?`),
	rapid.SampledFrom([]string{"0", "-0", "0.0", "-1.50", "1e10", "1E+10", "1e-10"}),
)

var positiveDecimalGen = rapid.OneOf(
	rapid.StringMatching(`[1-9][0-9]{0,20}(\.[0-9]{1,20})?([eE][+-]?[0-9]{1,3})?`),
	rapid.StringMatching(`0\.[0-9]{0,10}[1-9]([eE][+-]?[0-9]{1,3})?`),
	rapid.SampledFrom([]string{"0.01", "1e-3", "0.050", "10", "1.0"}),
)

var badDecimal = []any{"", "-", "01", "-01", "1.", ".5", "+1", "1e", "1e+", "1.5.2", "NaN", "Infinity", "-inf", "0x10", "1_000", "1,5", " 1", "1 ", "1\n", 7, 0.5}

var badStep = append([]any{"0", "0.00", "0e5", "0.0E-3", "-0", "-0.0", "-1", "-0.01", "-1e-3"}, badDecimal...)

var changeGen = rapid.OneOf(
	rapid.Float64Range(math.SmallestNonzeroFloat64, 2),
	rapid.SampledFrom([]float64{math.SmallestNonzeroFloat64, 1, 2}),
)

var badChange = []any{0, -0.5, math.Nextafter(2, 3), "0.5"}

var directionGen = rapid.SampledFrom([]string{"up", "down"})

var badDirection = []any{"both", "UP", "", 1}

func campaignTargetOf(t *rapid.T, r *rec, p string) map[string]any {
	status := rapid.SampledFrom([]string{"ran", "failing", "not-run"}).Draw(t, "status")
	target := map[string]any{
		"name":     textGen.Draw(t, "target name"),
		"path":     pathGen.Draw(t, "target path"),
		"found_by": rapid.SampledFrom([]string{"coverage", "name"}).Draw(t, "found_by"),
		"status":   status,
		"seconds":  rapid.OneOf(rapid.Just(0.0), rapid.Float64Range(0, 600)).Draw(t, "seconds"),
		"runs":     0,
	}
	scan := rapid.Bool().Draw(t, "sensitivity target")
	if scan {
		target["kind"] = "sensitivity"
	}
	r.closed(p)
	r.required(p, "name", "path", "found_by", "status", "seconds", "runs")
	r.bad(p, "name", badText...)
	r.bad(p, "path", badPath...)
	r.bad(p, "found_by", "import", 1)
	r.bad(p, "status", "skipped", 1)
	r.bad(p, "reason", badText...)
	r.bad(p, "seconds", -0.5, "1")
	r.bad(p, "runs", -1, 1.5, "1")
	r.bad(p, "inputs", -1, 1.5, "1")
	r.bad(p, "kind", "fuzz", "", 1)
	for _, k := range []string{"steps_run", "steps_declared"} {
		r.bad(p, k, 0, -1, 1.5, "1")
		if !scan || status != "ran" {
			r.bad(p, k, 1, 400)
		}
	}
	if scan {
		r.bad(p, "inputs", 0, 1)
	}
	if status == "ran" {
		target["runs"] = rapid.IntRange(1, 1000).Draw(t, "runs")
		if scan {
			declared := rapid.IntRange(1, 400).Draw(t, "steps_declared")
			target["steps_declared"] = declared
			target["steps_run"] = rapid.OneOf(rapid.Just(declared), rapid.IntRange(1, declared)).Draw(t, "steps_run")
			r.required(p, "steps_run", "steps_declared", "kind")
		} else if rapid.Bool().Draw(t, "counts inputs") {
			target["inputs"] = rapid.IntRange(0, 1<<40).Draw(t, "inputs")
		}
		r.bad(p, "runs", 0)
		if !scan {
			r.add("a target without step counts labelled sensitivity at "+p, p, op{at: p, key: "kind", val: "sensitivity"})
		}
		r.bad(p, "reason", "a target that ran has no reason")
		for _, s := range []string{"failing", "not-run"} {
			r.add("ran relabelled "+s+" at "+p, p, op{at: p, key: "status", val: s})
		}
		return target
	}
	target["reason"] = textGen.Draw(t, "reason")
	r.required(p, "reason")
	r.bad(p, "runs", 1)
	r.bad(p, "inputs", 0, 1)
	r.add(status+" relabelled ran at "+p, p, op{at: p, key: "status", val: "ran"})
	return target
}

func crasherOf(t *rapid.T, r *rec, p string) map[string]any {
	c := map[string]any{
		"target":         textGen.Draw(t, "crasher target"),
		"path":           pathGen.Draw(t, "crasher path"),
		"counterexample": textGen.Draw(t, "counterexample"),
		"reproduce":      textGen.Draw(t, "reproduce"),
		"reproduced":     rapid.Bool().Draw(t, "reproduced"),
	}
	if rapid.Bool().Draw(t, "has seed") {
		c["seed"] = seedGen.Draw(t, "seed")
	}
	if rapid.Bool().Draw(t, "has file") {
		c["file"] = pathGen.Draw(t, "file")
	}
	if rapid.Bool().Draw(t, "has note") {
		c["note"] = textGen.Draw(t, "note")
	}
	r.closed(p)
	r.required(p, "target", "path", "counterexample", "reproduce", "reproduced")
	for _, k := range []string{"target", "counterexample", "reproduce", "note"} {
		r.bad(p, k, badText...)
	}
	r.bad(p, "path", badPath...)
	r.bad(p, "file", badPath...)
	r.bad(p, "reproduced", "true", 1)
	r.bad(p, "seed", badSeed...)
	return c
}

func measurementOf(t *rapid.T, r *rec, p string) map[string]any {
	m := map[string]any{
		"target":    textGen.Draw(t, "measured target"),
		"path":      pathGen.Draw(t, "measured path"),
		"point":     textGen.Draw(t, "point"),
		"input":     textGen.Draw(t, "input"),
		"step":      positiveDecimalGen.Draw(t, "step"),
		"direction": directionGen.Draw(t, "direction"),
	}
	r.closed(p)
	r.required(p, "target", "path", "point", "input", "step", "direction")
	for _, k := range []string{"target", "point", "input", "error"} {
		r.bad(p, k, badText...)
	}
	r.bad(p, "path", badPath...)
	r.bad(p, "step", badStep...)
	r.bad(p, "direction", badDirection...)
	if rapid.Bool().Draw(t, "step failed") {
		m["error"] = textGen.Draw(t, "error")
		r.required(p, "error")
		r.bad(p, "outputs", map[string]any{"fee": map[string]any{"base": "1", "value": "2"}})
		return m
	}
	outputs := map[string]any{}
	for _, name := range rapid.SliceOfNDistinct(textGen, 1, 3, rapid.ID[string]).Draw(t, "outputs") {
		op := p + "/outputs/" + name
		outputs[name] = map[string]any{"base": decimalGen.Draw(t, "base"), "value": decimalGen.Draw(t, "value")}
		r.closed(op)
		r.required(op, "base", "value")
		r.bad(op, "base", badDecimal...)
		r.bad(op, "value", badDecimal...)
		r.bad(p+"/outputs", name, "1", []any{"1", "2"})
	}
	m["outputs"] = outputs
	r.required(p, "outputs")
	r.bad(p, "outputs", "x", map[string]any{})
	r.add("a measurement with outputs also has an error at "+p, p+"/outputs", op{at: p, key: "error", val: textGen.Draw(t, "stray error")})
	return m
}

func sensitivityOf(t *rapid.T, r *rec, p string) map[string]any {
	s := map[string]any{
		"point":     textGen.Draw(t, "point"),
		"input":     textGen.Draw(t, "input"),
		"step":      positiveDecimalGen.Draw(t, "step"),
		"direction": directionGen.Draw(t, "direction"),
	}
	change := map[string]any{
		"output":        textGen.Draw(t, "output"),
		"base":          decimalGen.Draw(t, "base"),
		"value":         decimalGen.Draw(t, "value"),
		"change":        changeGen.Draw(t, "change"),
		"median_change": changeGen.Draw(t, "median_change"),
	}
	r.closed(p)
	r.required(p, "point", "input", "step", "direction")
	for _, k := range []string{"point", "input", "output", "error"} {
		r.bad(p, k, badText...)
	}
	r.bad(p, "step", badStep...)
	for _, k := range []string{"base", "value"} {
		r.bad(p, k, badDecimal...)
	}
	r.bad(p, "direction", badDirection...)
	r.bad(p, "change", badChange...)
	r.bad(p, "median_change", badChange...)
	if rapid.Bool().Draw(t, "step failed") {
		s["error"] = textGen.Draw(t, "error")
		r.required(p, "error")
		for _, k := range slices.Sorted(maps.Keys(change)) {
			r.bad(p, k, change[k])
		}
		return s
	}
	for _, k := range slices.Sorted(maps.Keys(change)) {
		s[k] = change[k]
		r.required(p, k)
	}
	r.add("a changed output also has an error at "+p, p, op{at: p, key: "error", val: textGen.Draw(t, "stray error")})
	return s
}

var expectedSensitivityGen = rapid.Custom(func(t *rapid.T) sample {
	r := &rec{}
	r.root("x", map[string]any{})
	entries := []any{}
	for i := range rapid.IntRange(0, 3).Draw(t, "nentries") {
		p := "/" + idx(i)
		e := map[string]any{
			"path":      pathGen.Draw(t, "path"),
			"target":    textGen.Draw(t, "target"),
			"point":     textGen.Draw(t, "point"),
			"input":     textGen.Draw(t, "input"),
			"direction": directionGen.Draw(t, "direction"),
			"rationale": rapid.StringMatching(`[A-Za-z][A-Za-z ]{19,50}`).Draw(t, "why"),
			"approver":  rapid.StringMatching(`@?[a-z][a-z0-9]{2,10}`).Draw(t, "who"),
		}
		r.bad("", idx(i), "x")
		r.closed(p)
		r.required(p, "path", "target", "point", "input", "direction", "rationale", "approver")
		r.bad(p, "path", badPath...)
		for _, k := range []string{"target", "point", "input", "output"} {
			r.bad(p, k, badText...)
		}
		r.bad(p, "direction", badDirection...)
		r.bad(p, "max_change", badChange...)
		r.bad(p, "fails", false, "true", 1)
		r.bad(p, "rationale", "short", 7)
		r.bad(p, "approver", "TODO", "has space", "-lead", 7)
		output, size := textGen.Draw(t, "output"), changeGen.Draw(t, "max_change")
		if rapid.Bool().Draw(t, "fails") {
			e["fails"] = true
			r.required(p, "fails")
			r.bad(p, "output", output)
			r.bad(p, "max_change", size)
		} else {
			e["output"], e["max_change"] = output, size
			r.required(p, "output", "max_change")
			r.add("an expected change that also fails at "+p, p, op{at: p, key: "fails", val: true})
		}
		entries = append(entries, e)
	}
	return sample{entries, r.cs}
})

var campaignGen = rapid.Custom(func(t *rapid.T) sample {
	r := &rec{}
	tv := map[string]any{}
	for range rapid.IntRange(1, 3).Draw(t, "ntv") {
		tv[langGen.Draw(t, "tool")] = textGen.Draw(t, "ver")
	}
	targets, crashers, measurements := []any{}, []any{}, []any{}
	doc := map[string]any{"protocol": 1, "tool_versions": tv, "pinned_by": pinsOf(t, tv)}
	if env := environmentOf(t, r); env != nil {
		doc["environment"] = env
		r.bad("", "targets", []any{campaignTargetOf(t, &rec{}, "")})
		r.bad("", "crashers", []any{crasherOf(t, &rec{}, "")})
		r.bad("", "measurements", []any{measurementOf(t, &rec{}, "")})
		if rapid.Bool().Draw(t, "notools") {
			doc["tool_versions"], doc["pinned_by"] = map[string]any{}, map[string]any{}
		}
	} else {
		for i := range rapid.IntRange(0, 3).Draw(t, "ntargets") {
			targets = append(targets, campaignTargetOf(t, r, "/targets/"+idx(i)))
			r.bad("/targets", idx(i), "x")
		}
		for i := range rapid.IntRange(0, 2).Draw(t, "ncrashers") {
			crashers = append(crashers, crasherOf(t, r, "/crashers/"+idx(i)))
			r.bad("/crashers", idx(i), "x")
		}
		for i := range rapid.IntRange(0, 3).Draw(t, "nmeasurements") {
			measurements = append(measurements, measurementOf(t, r, "/measurements/"+idx(i)))
			r.bad("/measurements", idx(i), "x")
		}
		r.bad("", "tool_versions", map[string]any{})
	}
	doc["targets"], doc["crashers"], doc["measurements"] = targets, crashers, measurements
	if u := untrackedOf(t, doc["pinned_by"].(map[string]any)); u != nil {
		doc["untracked"] = u
	}
	r.root("x", []any{})
	r.closed("")
	r.required("", "protocol", "targets", "crashers", "measurements", "tool_versions", "pinned_by")
	r.bad("", "protocol", 0, 2, -1, "1")
	r.bad("", "targets", "x", map[string]any{})
	r.bad("", "crashers", "x", map[string]any{})
	r.bad("", "measurements", "x", map[string]any{})
	r.bad("", "tool_versions", "x", map[string]any{"go": ""}, map[string]any{"go": 7})
	r.bad("", "pinned_by", "x", map[string]any{"go": ""}, map[string]any{"go": 7})
	r.bad("", "untracked", "x", []any{}, []any{"go", "go"}, []any{7}, []any{""})
	return sample{doc, r.cs}
})

func findingsCampaignOf(t *rapid.T, r *rec) map[string]any {
	const p = "/campaign"
	targets := map[string]any{}
	for _, lang := range rapid.SliceOfNDistinct(langGen, 0, 2, rapid.ID[string]).Draw(t, "campaign langs") {
		lp := p + "/targets/" + lang
		list := []any{}
		for i := range rapid.IntRange(0, 2).Draw(t, "ntargets") {
			list = append(list, campaignTargetOf(t, r, lp+"/"+idx(i)))
			r.bad(lp, idx(i), "x")
		}
		targets[lang] = list
		r.bad(p+"/targets", lang, "x", map[string]any{})
	}
	r.closed(p)
	r.required(p, "budget_seconds", "seed", "targets")
	r.bad(p, "budget_seconds", -0.5, "300")
	r.bad(p, "seed", badSeed...)
	r.bad(p, "targets", "x", []any{})
	return map[string]any{
		"budget_seconds": rapid.Float64Range(0, 3600).Draw(t, "budget"),
		"seed":           seedGen.Draw(t, "seed"),
		"targets":        targets,
	}
}
