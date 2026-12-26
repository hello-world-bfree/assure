package schemas

import (
	"math"
	"strconv"
	"strings"

	"pgregory.net/rapid"
)

var seedGen = rapid.Map(rapid.OneOf(rapid.Uint64(), rapid.SampledFrom([]uint64{0, math.MaxUint64})), func(n uint64) string {
	return strconv.FormatUint(n, 10)
})

var badSeed = []any{"", "007", "-1", "1.5", "0x10", strings.Repeat("9", 21), 7}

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
	if status == "ran" {
		target["runs"] = rapid.IntRange(1, 1000).Draw(t, "runs")
		if rapid.Bool().Draw(t, "counts inputs") {
			target["inputs"] = rapid.IntRange(0, 1<<40).Draw(t, "inputs")
		}
		r.bad(p, "runs", 0)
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

var campaignGen = rapid.Custom(func(t *rapid.T) sample {
	r := &rec{}
	tv := map[string]any{}
	for range rapid.IntRange(1, 3).Draw(t, "ntv") {
		tv[langGen.Draw(t, "tool")] = textGen.Draw(t, "ver")
	}
	targets, crashers := []any{}, []any{}
	doc := map[string]any{"protocol": 0, "tool_versions": tv, "pinned_by": pinsOf(t, tv)}
	if env := environmentOf(t, r); env != nil {
		doc["environment"] = env
		r.bad("", "targets", []any{campaignTargetOf(t, &rec{}, "")})
		r.bad("", "crashers", []any{crasherOf(t, &rec{}, "")})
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
		r.bad("", "tool_versions", map[string]any{})
	}
	doc["targets"], doc["crashers"] = targets, crashers
	if u := untrackedOf(t, doc["pinned_by"].(map[string]any)); u != nil {
		doc["untracked"] = u
	}
	r.root("x", []any{})
	r.closed("")
	r.required("", "protocol", "targets", "crashers", "tool_versions", "pinned_by")
	r.bad("", "protocol", 1, 2, -1, "0")
	r.bad("", "targets", "x", map[string]any{})
	r.bad("", "crashers", "x", map[string]any{})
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
