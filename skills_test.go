package assureplugin_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hello-world-bfree/assure/internal/decode"
)

var skillUserOnly = map[string]bool{"assure-testing": false, "check": true, "bugfix": true, "audit": false}

func skillFile(t *testing.T, p string) (map[string]any, string, bool) {
	t.Helper()
	rest, ok := strings.CutPrefix(string(read(t, p)), "---\n")
	front, body, ok2 := strings.Cut(rest, "\n---\n")
	if !ok || !ok2 {
		t.Errorf("%s: no --- frontmatter block", p)
		return nil, "", false
	}
	doc, err := decode.YAML([]byte(front))
	m, isMap := doc.Value.(map[string]any)
	if err != nil || !isMap {
		t.Errorf("%s: frontmatter does not parse as a YAML mapping (%v); Claude Code then drops every key and the skill never triggers", p, err)
		return nil, "", false
	}
	return m, body, true
}

func checkSkillFront(t *testing.T, p, dir string, m map[string]any) {
	t.Helper()
	if name, _ := m["name"].(string); name != dir {
		t.Errorf("%s: name %q, want %q", p, m["name"], dir)
	}
	if d, _ := m["description"].(string); strings.TrimSpace(d) == "" {
		t.Errorf("%s: empty description; the description is the skill's only trigger", p)
	}
	want, listed := skillUserOnly[dir]
	got, set := m["disable-model-invocation"]
	if listed && want && got != true {
		t.Errorf("%s: disable-model-invocation %v; a workflow the model starts on its own can spawn agents unasked", p, got)
	}
	if listed && !want && set {
		t.Errorf("%s sets disable-model-invocation; guidance the model reaches for on its own (testing rules, audit) must stay model-invocable", p)
	}
}

func requireStrings(t *testing.T, skill, body string, required map[string]string) {
	t.Helper()
	for s, why := range required {
		if !strings.Contains(body, s) {
			t.Errorf("%s does not contain %q, %s", skill, s, why)
		}
	}
}

func TestSkillFilesDeclareTheirInvocation(t *testing.T) {
	if _, err := os.Stat("plugin/commands"); err == nil {
		t.Error("plugin/commands exists; workflows ship as skills only")
	}
	paths, err := filepath.Glob("plugin/skills/*/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	bodies := map[string]string{}
	for _, p := range paths {
		dir := filepath.Base(filepath.Dir(p))
		if _, known := skillUserOnly[dir]; !known {
			t.Errorf("%s ships a skill outside the plugin's set %v; a retired workflow left behind still triggers", p, skillUserOnly)
		}
		if m, body, ok := skillFile(t, p); ok {
			checkSkillFront(t, p, dir, m)
			bodies[dir] = body
		}
	}
	for dir := range skillUserOnly {
		if _, ok := bodies[dir]; !ok {
			t.Errorf("plugin/skills/%s/SKILL.md is missing or unparsable", dir)
		}
	}
	if !strings.Contains(bodies["assure-testing"], "assure reference") {
		t.Error("assure-testing does not point to `assure reference`, the only source of language-specific guidance")
	}
	for _, s := range []string{"fix(<scope>):", "assure:verifier", "assure:implementer"} {
		if !strings.Contains(bodies["bugfix"], s) {
			t.Errorf("bugfix does not contain %q", s)
		}
	}
	requireStrings(t, "bugfix", bodies["bugfix"], map[string]string{
		"- a finding id":   "the input `/assure:bugfix <finding id>` passes; the audit skill hands every crasher over that way",
		"assure reference": "the source of each language's form for committing a counterexample as a regression test",
	})
	requireStrings(t, "audit", bodies["audit"], map[string]string{
		"assure audit":                "the command that measures test strength and writes findings.json",
		"assure:verifier":             "the agent that hardens tests and changes tests only; any other agent may edit code to make a finding vanish",
		"assure.local.md":             "the untracked repository destination config; without it documented findings skip the repository's chosen destination",
		"`test:` or `test(<scope>):`": "the commit typing for hardening tests; any fix subject in the range makes evaluate demand every changed test fail on base, and a hardening test passes there",
	})
	if strings.Contains(bodies["bugfix"], "Assure-Kind") {
		t.Error("bugfix tells the human to add the Assure-Kind trailer; assure no longer reads it, so the commit subject typed fix is what makes VER-FAIL-ON-BASE run")
	}
}

func TestAssureTestingKeepsItsRulesInline(t *testing.T) {
	body := string(read(t, "plugin/skills/assure-testing/SKILL.md"))
	for _, h := range []string{"## Generators reach every case of the documented rule", "## Assertions come from the documentation"} {
		if !strings.Contains(body, h) {
			t.Errorf("assure-testing/SKILL.md has no %q section", h)
		}
	}
	if m := regexp.MustCompile(`\]\([^)#:]+\.md[^)]*\)`).FindString(body); m != "" {
		t.Errorf("assure-testing/SKILL.md links a sibling file %s; verifier preloads only SKILL.md and may not be allowed to read the plugin's directory", m)
	}
}

func TestAssureTestingKeepsHumanOnlyFilesFromAgents(t *testing.T) {
	body := strings.Join(strings.Fields(string(read(t, "plugin/skills/assure-testing/SKILL.md"))), " ")
	for file, rule := range map[string]string{
		"expected-sensitivity.yaml": "Agents may not edit `expected-sensitivity.yaml`.",
		"coverage-resolutions.yaml": "Agents may not edit it.",
	} {
		if !strings.Contains(body, "`"+file+"`") || !strings.Contains(body, rule) {
			t.Errorf("assure-testing/SKILL.md does not name %s and say %q; an agent could then approve its own findings", file, rule)
		}
	}
}

func TestAuditSkillDocumentsEveryFindingKind(t *testing.T) {
	var schema struct {
		Properties struct {
			Findings struct {
				Items struct {
					Properties struct {
						Kind struct {
							Enum []string `json:"enum"`
						} `json:"kind"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"findings"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(read(t, auditFindingsSchemaPath), &schema); err != nil {
		t.Fatalf("%s: %v", auditFindingsSchemaPath, err)
	}
	kinds := schema.Properties.Findings.Items.Properties.Kind.Enum
	if len(kinds) == 0 {
		t.Fatalf("%s: no enum at properties.findings.items.properties.kind; this test would check nothing", auditFindingsSchemaPath)
	}
	const skill = "plugin/skills/audit/SKILL.md"
	_, body, ok := skillFile(t, skill)
	if !ok {
		return
	}
	for _, kind := range kinds {
		if entry := "- `" + kind + "`:"; !strings.Contains("\n"+body, "\n"+entry) {
			t.Errorf("%s has no list entry starting %q; the agent walking findings is not told what that kind means", skill, entry)
		}
	}
}
