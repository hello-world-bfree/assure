package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

type inputs = map[string]any

type (
	basePoint struct {
		name string
		in   inputs
	}
	inputStep struct {
		input string
		size  float64
	}
)

// tsDeclaration is a sensitivity target as data, so that the TypeScript source and the expected
// measurements come from the same points and steps.
type tsDeclaration struct {
	points []basePoint
	steps  []inputStep
}

// source declares the target. body is the body of its run function, whose parameter is p.
func (d tsDeclaration) source(t *testing.T, imports, body string) string {
	t.Helper()
	text := func(v any) string {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	src := imports + "\nexport const points = {\n"
	for _, p := range d.points {
		src += "  " + text(p.name) + ": " + text(p.in) + ",\n"
	}
	src += "};\n\nexport const steps = {\n"
	for _, s := range d.steps {
		src += "  " + text(s.input) + ": " + text(s.size) + ",\n"
	}
	return src + "};\n\nexport async function run(p: any) {\n" + body + "\n}\n"
}

type wantStep struct {
	point, input, direction string
	size                    float64
	base, in                inputs
}

// scan lists the steps in the order the design gives: declared points, declared steps, up before down.
func (d tsDeclaration) scan() []wantStep {
	var out []wantStep
	for _, p := range d.points {
		for _, s := range d.steps {
			for _, direction := range []string{"up", "down"} {
				delta := s.size
				if direction == "down" {
					delta = -delta
				}
				in := maps.Clone(p.in)
				in[s.input] = p.in[s.input].(float64) + delta
				out = append(out, wantStep{p.name, s.input, direction, s.size, p.in, in})
			}
		}
	}
	return out
}

// runs lists the inputs of every run of a scan.
func (d tsDeclaration) runs() []inputs {
	var out []inputs
	for i, s := range d.scan() {
		first := i%(2*len(d.steps)) == 0
		if first && i > 0 {
			out = append(out, d.points[i/(2*len(d.steps))-1].in)
		}
		if first {
			out = append(out, s.base)
		}
		out = append(out, s.in)
	}
	return append(out, d.points[len(d.points)-1].in)
}

func sameNumber(text string, want float64) bool {
	got, err := strconv.ParseFloat(text, 64)
	return err == nil && got == want
}

// check compares every measurement with calc's outputs for the same inputs.
func (d tsDeclaration) check(t *testing.T, res campaignResult, path string, calc func(inputs) map[string]float64) {
	t.Helper()
	want, got, x := d.scan(), res.measured(path), res.targets[path]
	if x.Status != "ran" || x.FoundBy != "coverage" || x.StepsRun != len(want) || x.StepsDeclared != len(want) || len(got) != len(want) {
		t.Errorf("%s: %+v with %d measurements, want %d steps", path, x, len(got), len(want))
		return
	}
	for i, w := range want {
		w.check(t, got[i], calc(w.base), calc(w.in))
	}
}

func (w wantStep) check(t *testing.T, m adapterproto.Measurement, before, after map[string]float64) {
	t.Helper()
	if m.Point != w.point || m.Input != w.input || m.Direction != w.direction || !sameNumber(m.Step, w.size) || m.Error != "" {
		t.Errorf("%s: %+v, want %s of %s at %s by %v", m.Path, m, w.direction, w.input, w.point, w.size)
		return
	}
	if !slices.Equal(slices.Sorted(maps.Keys(m.Outputs)), slices.Sorted(maps.Keys(before))) {
		t.Errorf("%s: %+v, want the outputs of %v", m.Path, m, before)
	}
	for out, o := range m.Outputs {
		if !sameNumber(o.Base, before[out]) || !sameNumber(o.Value, after[out]) {
			t.Errorf("%s: %s of %s at %s moved %s from %s to %s, want from %v to %v", m.Path, w.direction, w.input, w.point, out, o.Base, o.Value, before[out], after[out])
		}
	}
}

const feesTS = `export function fee(amount: number, rate: number, currency: string): number {
  return Math.min(amount * rate + (currency === "USD" ? 0 : 1), 500);
}

export function units(n: bigint): bigint {
  return n * 3n;
}

export function beside(n: number): number {
  return n + 1;
}
`

var feeLines = [][2]int{{1, 7}}

// The project's own setup gives the surcharge. Every option here would stop the driver, hide the
// declarations or lose the coverage if it applied to a scan.
const scanConfigTS = `import { fileURLToPath } from "node:url";
import { defineConfig } from "vitest/config";

export default defineConfig(async () => ({
  resolve: { alias: { "@core": fileURLToPath(new URL("./src", import.meta.url)) } },
  test: {
    setupFiles: ["./vitest.setup.ts"], include: ["tests/**/*.test.ts"], exclude: ["src/**", "checks/**", "**/*.sensitivity.*", "**/*.assure*"],
    testTimeout: 150, hookTimeout: 150, retry: 3, bail: 1,
    coverage: { enabled: true, include: ["lib/**"], exclude: ["src/**"], thresholds: { 100: true }, reportsDirectory: "coverage" },
  },
}));
`

// Each run is recorded, with the processes that must be gone when the campaign ends.
const recordRunTS = `import { appendFileSync } from "node:fs";

export function runs(name: string, p: unknown): void {
  appendFileSync(process.env.RECORD + "/pids", process.pid + "\n" + process.ppid + "\n");
  appendFileSync(process.env.RECORD + "/" + name, JSON.stringify(p) + "\n");
}
`

func scanUnit(prefix, config string, files map[string]string) map[string]string {
	out := map[string]string{prefix + "src/fees.ts": feesTS, prefix + "tests/record.ts": recordRunTS, prefix + "vitest.config.ts": config, prefix + "vitest.setup.ts": "(globalThis as any).surcharge = 0.25;\n"}
	for name, src := range files {
		out[prefix+name] = src
	}
	return out
}

// Sums such as 0.1 + 0.2 need all their digits, and the last point's need an exponent.
var (
	feeTarget = tsDeclaration{
		points: []basePoint{
			{"below cap", inputs{"amount": 24_999.0, "rate": 0.02, "currency": "USD", "tiers": []any{1.0, []any{2.0}}, "terms": inputs{"caps": []any{inputs{"at": 1.0}}}}},
			{`"zero" \ é`, inputs{"amount": 0.0, "rate": 0.1, "currency": "EUR", "tiers": nil}},
			{"large", inputs{"amount": 1e21, "rate": 1e-7, "currency": "USD", "tiers": []any{}}},
		},
		steps: []inputStep{{"rate", 0.2}, {"amount", 1}},
	}
	aliasTarget = tsDeclaration{
		points: []basePoint{{"low", inputs{"amount": 8.0}}, {"high", inputs{"amount": 498.5}}},
		steps:  []inputStep{{"amount", 2}},
	}
	oneDay  = tsDeclaration{points: []basePoint{{"first_day", inputs{"days": 1.0}}}, steps: []inputStep{{"days", 1}}}
	twoDays = tsDeclaration{points: append(slices.Clone(oneDay.points), basePoint{"fifth_day", inputs{"days": 5.0}}), steps: oneDay.steps}
)

func feeOf(amount, rate float64, currency any) float64 {
	fee := amount * rate
	if currency != "USD" {
		fee++
	}
	return min(fee, 500)
}

const (
	fromSrc    = "import { beside, fee, units } from \"./fees\";\nimport { runs } from \"../tests/record\";\n"
	fromChecks = "import { beside, fee, units } from \"../src/fees\";\nimport { runs } from \"../tests/record\";\n"
	oddDir     = "checks/[id]/(group)/@slot+{x,y}!/"
)

// failingSteps has a step for each way to fail, named after its input. Each body runs when its input is
// above 0, and the last one ends the process.
var failingSteps = []struct{ input, body, says string }{
	{"throws", `throw new RangeError("window overrun");`, "window overrun"},
	{"text", `throw "no days left";`, "no days left"},
	{"silent", `throw undefined;`, "undefined"},
	{"rejects", `return Promise.reject(new Error("no rates"));`, "no rates"},
	{"later", `await new Promise((_, no) => setTimeout(() => no(new Error("too late")), 5));`, "too late"},
	{"places", `throw new Error("cannot read " + import.meta.filename);`, "cannot read checks/steps.sensitivity.ts"},
	{"tmpdir", `throw new Error("cannot write " + tmpdir() + "/x");`, "cannot write $TMPDIR/x"},
	{"cwd", `throw new Error("no data in " + process.cwd());`, "no data in "},
	{"long", `throw new Error((import.meta.filename + " ").repeat(500));`, strings.TrimSpace(strings.Repeat("checks/steps.sensitivity.ts ", 500))},
	{"nan", `return { fee: NaN, days: 1 };`, `"fee" is NaN`},
	{"infinite", `return { fee: 1, days: -1 / 0 };`, `"days" is -Infinity`},
	{"omits", `return { days: 1 };`, `"fee"`},
	{"list", `return [1];`, "object"},
	{"nothing", `return undefined;`, "object"},
	{"exits", `process.exit(0);`, "process.exit"},
	{"dies", `process.kill(process.pid, "SIGKILL");`, "vitest ended"},
}

func failingStepsTS() string {
	var point, steps, body strings.Builder
	for _, s := range failingSteps {
		fmt.Fprintf(&point, "%s: 0, ", s.input)
		fmt.Fprintf(&steps, "%s: 1, ", s.input)
		fmt.Fprintf(&body, "  if (p.%s > 0) { %s }\n", s.input, s.body)
	}
	return fromChecks + "import { tmpdir } from \"node:os\";\n\nexport const points = { p: { " + point.String() + "} };\nexport const steps = { " + steps.String() + "after: 1 };\npoints.p[\"after\" as never] = 0 as never;\n" +
		"export async function run(p: any) {\n" + body.String() + "  runs(\"steps\", p);\n  return { fee: fee(1, 2, \"USD\"), days: 1 };\n}\n"
}

// referenceExample is the declaration that reference.md shows.
func referenceExample(t *testing.T) string {
	t.Helper()
	_, section, ok := strings.Cut(readFile(t, "reference.md"), "\n## Sensitivity targets")
	section, _, _ = strings.Cut(section, "\n## ")
	_, code, fenced := strings.Cut(section, "```ts\n")
	code, _, closed := strings.Cut(code, "```")
	if !ok || !fenced || !closed {
		t.Fatal("reference.md has no TypeScript example under \"Sensitivity targets\"")
	}
	return code
}

// objectsTS declares the points of twoDays with values that JSON does not have, which both points share. run
// changes the plain ones, and returns what it was given.
const objectsTS = fromChecks + `
class Calendar {
  #offset = 4;
  after(days: number) { return days + this.#offset; }
}
const loop: any = { log: [0] };
loop.self = loop;
export const points: any = { first_day: { days: 1, calendar: new Calendar(), at: new Date(5), table: new Map([["usd", 6]]), loop, bare: Object.assign(Object.create(null), { log: [0] }) } };
points.first_day.whole = points.first_day;
points.fifth_day = { ...points.first_day, days: 5 };
export const steps = { days: 1 };
export function run(p: any) {
  const declared = points.first_day;
  const out = {
    fee: fee(p.days, 2, "USD"), after: p.calendar.after(p.days), at: p.at.getTime(), usd: p.table.get("usd"),
    cyclic: Number(p.loop.self.self === p.loop.self), given: p.loop.self.log.length + p.bare.log.length + p.whole.loop.log.length,
    declared: declared.loop.log.length + declared.bare.log.length,
  };
  for (const o of [p.loop, p.bare, p.whole.loop]) o.log.push(1);
  return out;
}
`

// projectsTS has three projects. The declaration in checks/ is outside the root of the first, whose name
// starts the same, and inside those of the others.
const projectsTS = `import { defineConfig } from "vitest/config";

const project = (name: string, root: string) => ({ test: { name, root, env: { PROJECT: name }, include: ["*.test.ts"] } });
export default defineConfig({ test: { projects: [project("1", "./check"), project("2", "./checks"), project("3", "./checks")] } });
`

const innerUnit = quotedUnit + "packages/p/"

func TestCampaignScansWithRealVitest(t *testing.T) {
	t.Parallel()
	files := scanUnit(quotedUnit, scanConfigTS, map[string]string{
		"tests/example.test.ts": "import { test } from \"vitest\";\nimport { fee } from \"../src/fees\";\nimport { runs } from \"./record\";\n\ntest(\"example\", () => { runs(\"example\", fee(1, 1, \"USD\")); });\n",
		"src/fee.sensitivity.ts": feeTarget.source(t, fromSrc, `  runs("fee", p);
  const out = { fee: fee(p.amount, p.rate, p.currency), "in amount": p.amount, rate: p.rate };
  console.log(JSON.stringify({ outputs: { fee: "1" } }));
  Object.assign(p, { amount: 1e9, currency: "ruined" });
  delete p.rate;
  p.tiers?.push(9);
  p.tiers?.[1]?.push?.(9);
  if (p.terms) p.terms.caps[0].at = "ruined";
  if (p.terms) p.terms.added = 1;
  return out;`),
		oddDir + "alias.sensitivity.tsx": aliasTarget.source(t, "import { fee } from \"@core/fees\";\n", "  return { fee: fee(p.amount, 1, \"EUR\") };"),
		"checks/async.sensitivity.ts": oneDay.source(t, fromChecks, `  await new Promise((done) => setTimeout(done, 200));
  return { due: fee(p.days, 2, "USD") + (globalThis as any).surcharge };`),
		"checks/big.sensitivity.mts": fromChecks + "export const points = { p: { n: 9007199254740993n, share: 0.5 } };\nexport const steps = { n: 2n, share: 0.25 };\n" +
			"export const run = (p: any) => ({ units: units(p.n), share: p.share });\n",
		"checks/steps.sensitivity.ts":      failingStepsTS(),
		"checks/beside.sensitivity.ts":     oneDay.source(t, fromChecks, "  runs(\"beside\", p);\n  return { x: beside(p.days), fee: fee === undefined ? 1 : 0 };"),
		"checks/objects.sensitivity.ts":    objectsTS,
		"checks/onlyatstep.sensitivity.ts": oneDay.source(t, fromChecks, "  if (p.days !== 1) fee(1, 1, \"USD\");\n  return { x: beside(p.days) };"),
	})
	// The unit around this one can run its declaration too, with another surcharge.
	maps.Copy(files, scanUnit(innerUnit, scanConfigTS, map[string]string{
		"vitest.setup.ts":           "(globalThis as any).surcharge = 0.5;\n",
		"checks/own.sensitivity.ts": oneDay.source(t, fromChecks, "  return { due: fee(p.days, 2, \"USD\") + (globalThis as any).surcharge };"),
	}))
	maps.Copy(files, scanUnit("projects/", projectsTS, map[string]string{
		"check/.gitkeep":                "",
		"checks/project.sensitivity.ts": oneDay.source(t, fromChecks, "  runs(\"project\", p);\n  return { fee: fee(p.days, 2, \"USD\"), project: Number(process.env.PROJECT) };"),
		"src/unrooted.sensitivity.ts":   oneDay.source(t, fromSrc, "  runs(\"unrooted\", p);\n  return { fee: fee(p.days, 2, \"USD\") };"),
		"src/shop.ts":                   "export const fee = (amount: number, rate: number, currency: string) => (currency === \"USD\" ? Math.min(amount * rate, 500) : NaN);\n",
		"src/shop.sensitivity.ts":       strings.Replace(referenceExample(t), "./fees", "./shop", 1),
	}))
	f := realUnits(t, []string{quotedUnit, innerUnit, "projects/"}, files)
	scope := adapterkit.Scope{{Path: quotedUnit + "src/fees.ts", Ranges: feeLines}, {Path: innerUnit + "src/fees.ts", Ranges: feeLines}, {Path: "projects/src/fees.ts", Ranges: feeLines}, {Path: "projects/src/shop.ts"}}
	cache := filepath.Join(t.TempDir(), "coverage")
	campaign := func() (campaignResult, string) {
		rec := t.TempDir()
		// Every scan here ends by itself, so the budget is only the limit for a slow machine.
		got := campaignCall{campaignFixture: f, scope: scope, cache: cache, record: rec, budget: 5 * time.Minute}.run(t)
		for i := range got.Targets {
			got.Targets[i].Seconds = 0
		}
		checkGone(t, filepath.Join(rec, "pids"))
		return got, rec
	}
	got, first := campaign()
	again, second := campaign()

	quoted := func(path string) string { return quotedUnit + path }
	got.wantTargets(t, map[string]string{
		quoted("src/fee.sensitivity.ts"): "ran", quoted(oddDir + "alias.sensitivity.tsx"): "ran", quoted("checks/async.sensitivity.ts"): "ran",
		quoted("checks/big.sensitivity.mts"): "ran", quoted("checks/steps.sensitivity.ts"): "ran",
		quoted("checks/objects.sensitivity.ts"): "ran", innerUnit + "checks/own.sensitivity.ts": "ran",
		"projects/checks/project.sensitivity.ts": "ran", "projects/src/unrooted.sensitivity.ts": "ran", "projects/src/shop.sensitivity.ts": "ran",
	})
	t.Run("measurements", func(t *testing.T) {
		feeTarget.check(t, got, quoted("src/fee.sensitivity.ts"), func(p inputs) map[string]float64 {
			amount, rate := p["amount"].(float64), p["rate"].(float64)
			return map[string]float64{"fee": feeOf(amount, rate, p["currency"]), "in amount": amount, "rate": rate}
		})
		aliasTarget.check(t, got, quoted(oddDir+"alias.sensitivity.tsx"), func(p inputs) map[string]float64 {
			return map[string]float64{"fee": feeOf(p["amount"].(float64), 1, "EUR")}
		})
		oneDay.check(t, got, quoted("checks/async.sensitivity.ts"), func(p inputs) map[string]float64 {
			return map[string]float64{"due": 2*p["days"].(float64) + 0.25}
		})
		twoDays.check(t, got, quoted("checks/objects.sensitivity.ts"), func(p inputs) map[string]float64 {
			days := p["days"].(float64)
			return map[string]float64{"fee": 2 * days, "after": days + 4, "at": 5, "usd": 6, "cyclic": 1, "given": 3, "declared": 2}
		})
		oneDay.check(t, got, innerUnit+"checks/own.sensitivity.ts", func(p inputs) map[string]float64 {
			return map[string]float64{"due": 2*p["days"].(float64) + 0.5}
		})
		oneDay.check(t, got, "projects/checks/project.sensitivity.ts", func(p inputs) map[string]float64 {
			return map[string]float64{"fee": 2 * p["days"].(float64), "project": 2}
		})
	})
	t.Run("bigint", func(t *testing.T) { checkBigint(t, got, quoted("checks/big.sensitivity.mts")) })
	t.Run("failing steps", func(t *testing.T) { checkFailingSteps(t, got, quoted("checks/steps.sensitivity.ts")) })
	t.Run("reference example", func(t *testing.T) { checkReferenceExample(t, got, "projects/src/shop.sensitivity.ts") })
	t.Run("runs", func(t *testing.T) {
		wantRuns(t, first, "fee", feeTarget, true)
		wantRuns(t, second, "fee", feeTarget, false)
		// With projects, each run happens in one of them.
		wantRuns(t, first, "project", oneDay, true)
		wantRuns(t, first, "unrooted", oneDay, true)
		if lines := strings.Fields(readFile(t, filepath.Join(first, "beside"))); len(lines) != 1 {
			t.Errorf("the declaration that misses the scope ran at %v; discovery runs its base point once", lines)
		}
		for _, rec := range []string{first, second} {
			if _, err := os.Stat(filepath.Join(rec, "example")); err == nil {
				t.Error("the campaign ran an example-based test")
			}
		}
	})
	if !reflect.DeepEqual(got.Campaign, again.Campaign) {
		t.Errorf("a campaign that reused the coverage reports\n%+v\nwant what the first one reported\n%+v", again.Campaign, got.Campaign)
	}
}

// wantRuns compares the inputs of every run. A campaign without cached coverage runs the base points first.
func wantRuns(t *testing.T, rec, name string, d tsDeclaration, discovery bool) {
	t.Helper()
	var want, got []inputs
	if discovery {
		for _, p := range d.points {
			want = append(want, p.in)
		}
	}
	want = append(want, d.runs()...)
	for line := range strings.Lines(readFile(t, filepath.Join(rec, name))) {
		var in inputs
		if err := json.Unmarshal([]byte(line), &in); err != nil {
			t.Fatal(err)
		}
		got = append(got, in)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s ran with\n%v\nwant\n%v\n(discovery %v); a point runs, then its steps, then the point again, and only the stepped input moves", name, got, want, discovery)
	}
}

func checkBigint(t *testing.T, got campaignResult, path string) {
	t.Helper()
	step := func(input, size, direction, units, share string) adapterproto.Measurement {
		return adapterproto.Measurement{
			Target: filepath.Base(path), Path: path, Point: "p", Input: input, Step: size, Direction: direction,
			Outputs: map[string]adapterproto.OutputChange{"units": {Base: "27021597764222979", Value: units}, "share": {Base: "0.5", Value: share}},
		}
	}
	want := []adapterproto.Measurement{
		step("n", "2", "up", "27021597764222985", "0.5"), step("n", "2", "down", "27021597764222973", "0.5"),
		step("share", "0.25", "up", "27021597764222979", "0.75"), step("share", "0.25", "down", "27021597764222979", "0.25"),
	}
	if ms := got.measured(path); !reflect.DeepEqual(ms, want) {
		t.Errorf("%+v\nwant %+v; a double cannot hold these integers", ms, want)
	}
}

func checkFailingSteps(t *testing.T, got campaignResult, path string) {
	t.Helper()
	ms, x := got.measured(path), got.targets[path]
	// The process ends when the last input is raised. That input is not lowered, nor is the next one stepped.
	if want := 2*len(failingSteps) - 1; len(ms) != want || x.StepsDeclared != want+3 {
		t.Fatalf("%+v with %d measurements, want %d of %d steps", x, len(ms), want, want+3)
	}
	for i, m := range ms {
		s, direction := failingSteps[i/2], []string{"up", "down"}[i%2]
		if m.Input != s.input || m.Direction != direction || m.Point != "p" {
			t.Errorf("measurement %d is %+v, want %s %s", i, m, s.input, direction)
			continue
		}
		if direction == "down" && (m.Error != "" || !maps.Equal(m.Outputs, map[string]adapterproto.OutputChange{"fee": {Base: "2", Value: "2"}, "days": {Base: "1", Value: "1"}})) {
			t.Errorf("%+v; the step succeeds, whatever the one before it did", m)
		}
		if direction == "up" && (!strings.Contains(m.Error, s.says) || len(m.Outputs) > 0) {
			t.Errorf("%+v; its error mentions %q", m, s.says)
		}
	}
}

// checkReferenceExample expects the example's own claim: a cap within one step of below_cap.
func checkReferenceExample(t *testing.T, got campaignResult, path string) {
	t.Helper()
	ms := got.measured(path)
	var seen []string
	for _, m := range ms {
		seen = append(seen, m.Point+" "+m.Input+" "+m.Direction)
	}
	if want := strings.Split("below_cap amount up,below_cap amount down,below_cap rate up,below_cap rate down,small amount up,small amount down,small rate up,small rate down", ","); !slices.Equal(seen, want) {
		t.Fatalf("steps %q, want %q", seen, want)
	}
	for i, want := range [][2]float64{{499.98, 500}, {499.98, 499.96}, {499.98, 500}, {499.98, 497.4801}, {2, 2.02}, {2, 1.98}, {2, 2.01}, {2, 1.99}} {
		o := ms[i].Outputs["fee"]
		for j, text := range []string{o.Base, o.Value} {
			if f, err := strconv.ParseFloat(text, 64); err != nil || math.Abs(f-want[j]) > 1e-9 {
				t.Errorf("%s moved the fee from %q to %q, want %v", seen[i], o.Base, o.Value, want)
			}
		}
	}
}

const (
	goodPoints = "export const points = { month_start: { days: 1 }, month_end: { days: 31 } };\n"
	goodSteps  = "export const steps = { days: 1 };\n"
	goodRun    = "export const run = (p: any) => ({ fee: fee(p.days, 2, \"USD\") });\n"
)

func atMonthEnd(statement string) string {
	return goodPoints + goodSteps + "export async function run(p: any) {\n  if (p.days === 31) { " + statement + " }\n  return { fee: fee(p.days, 2, \"USD\"), days: 1 };\n}\n"
}

// refusals are the declarations that are not measured.
var refusals = map[string]struct {
	src, status string
	reason      []string
}{
	"no-points":        {goodSteps + goodRun, "not-run", []string{"malformed", "points"}},
	"list-points":      {"export const points = [{ days: 1 }];\n" + goodSteps + goodRun, "not-run", []string{"malformed", "points"}},
	"no-steps":         {goodPoints + goodRun, "not-run", []string{"malformed", "steps"}},
	"null-steps":       {goodPoints + "export const steps = null;\n" + goodRun, "not-run", []string{"malformed", "steps"}},
	"no-run":           {goodPoints + goodSteps, "not-run", []string{"malformed", "run"}},
	"object-run":       {goodPoints + goodSteps + "export const run = { fee: 1 };\n", "not-run", []string{"malformed", "run"}},
	"empty-points":     {"export const points = {};\n" + goodSteps + goodRun, "not-run", []string{"malformed", "no base points"}},
	"number-point":     {"export const points = { month_end: 31 };\n" + goodSteps + goodRun, "not-run", []string{"malformed", `"month_end"`}},
	"empty-steps":      {goodPoints + "export const steps = {};\n" + goodRun, "not-run", []string{"malformed", "no steps"}},
	"zero-step":        {goodPoints + "export const steps = { days: 0 };\n" + goodRun, "not-run", []string{"malformed", `"days"`, "0", "positive"}},
	"negative-step":    {goodPoints + "export const steps = { days: -0.5 };\n" + goodRun, "not-run", []string{"malformed", `"days"`, "-0.5", "positive"}},
	"zero-bigint-step": {"export const points = { p: { days: 1n } };\nexport const steps = { days: 0n };\n" + goodRun, "not-run", []string{"malformed", `"days"`, "0", "positive"}},
	"nan-step":         {goodPoints + "export const steps = { days: NaN };\n" + goodRun, "not-run", []string{"malformed", `"days"`, "NaN"}},
	"text-step":        {goodPoints + "export const steps = { days: \"1\" };\n" + goodRun, "not-run", []string{"malformed", `"days"`, "string"}},
	"lacks-input":      {"export const points = { month_start: { days: 1, hours: 1 }, month_end: { days: 31 } };\nexport const steps = { days: 1, hours: 1 };\n" + goodRun, "not-run", []string{"malformed", `"hours"`, `"month_end"`}},
	"inherits-input":   {"export const points = { p: { days: 1 } };\nexport const steps = { toString: 1 };\n" + goodRun, "not-run", []string{"malformed", `"toString"`, `"p"`}},
	"mixes-types":      {goodPoints + "export const steps = { days: 1n };\n" + goodRun, "not-run", []string{"malformed", `"days"`, "bigint", "number"}},
	"text-input":       {"export const points = { p: { days: \"1\" } };\n" + goodSteps + goodRun, "not-run", []string{"malformed", `"days"`, "string", "number"}},
	"counts":           {goodPoints + goodSteps + "let calls = 0;\nexport const run = (p: any) => ({ fee: fee(p.days, 2, \"USD\"), calls: ++calls });\n", "not-run", []string{"not repeatable"}},
	"clock":            {goodPoints + goodSteps + "export async function run(p: any) {\n  await new Promise((done) => setTimeout(done, 5));\n  return { fee: fee(p.days, 2, \"USD\"), now: Date.now() };\n}\n", "not-run", []string{"not repeatable"}},

	"does-not-load":  {"import \"./absent\";\n" + goodPoints + goodSteps + goodRun, "failing", []string{"load", "./absent"}},
	"throws-at-load": {goodPoints + goodSteps + goodRun + "throw new Error(\"no table\");\n", "failing", []string{"load", "no table"}},
	"base-error":     {atMonthEnd("throw new Error(\"no rates in \" + import.meta.filename);"), "failing", []string{`"month_end"`, "no rates in src/base-error.sensitivity.ts"}},
	"base-cwd":       {atMonthEnd("throw new Error(\"no data in \" + process.cwd());"), "failing", []string{`"month_end"`, "no data in "}},
	"base-rejects":   {atMonthEnd("return Promise.reject(new Error(\"no rates\"));"), "failing", []string{`"month_end"`, "no rates"}},
	"base-nan":       {atMonthEnd("return { fee: 1, days: 0 / 0 };"), "failing", []string{`"month_end"`, `"days"`, "NaN"}},
	"base-infinite":  {atMonthEnd("return { fee: 1 / 0, days: 1 };"), "failing", []string{`"month_end"`, `"fee"`, "Infinity"}},
	"base-nothing":   {atMonthEnd("return null;"), "failing", []string{`"month_end"`, "object"}},
	"base-empty":     {atMonthEnd("return {};"), "failing", []string{`"month_end"`, "no outputs"}},
	"base-dies":      {atMonthEnd("process.kill(process.pid, \"SIGKILL\");"), "failing", []string{`"month_end"`, "vitest ended"}},
}

// The unit has no test file, so vitest has nothing of its own to list.
func TestCampaignRefusesDeclarationsWithRealVitest(t *testing.T) {
	t.Parallel()
	files := map[string]string{"src/fees.ts": feesTS, "src/good.sensitivity.ts": "import { fee } from \"./fees\";\n" + goodPoints + goodSteps + goodRun}
	want := map[string]string{"src/good.sensitivity.ts": "ran"}
	for name, r := range refusals {
		path := "src/" + name + ".sensitivity.ts"
		files[path], want[path] = "import { fee } from \"./fees\";\n"+r.src, r.status
	}
	// This package is not a unit of the campaign: it holds no scoped file.
	const imports = "import { fee } from \"../../src/fees\";\n"
	maps.Copy(files, map[string]string{
		"packages/p/package.json":             "{}",
		"packages/p/vitest.config.ts":         scanConfigTS,
		"packages/p/src/table.ts":             "export const days = 1;\n",
		"packages/p/good.sensitivity.ts":      imports + goodPoints + goodSteps + goodRun,
		"packages/p/red.sensitivity.ts":       imports + atMonthEnd("fee(1, 1, \"USD\"); throw new Error(\"no rates\");"),
		"packages/p/aliased.sensitivity.ts":   imports + "import \"@core/table\";\n" + goodPoints + goodSteps + goodRun,
		"packages/own/aliased.sensitivity.ts": imports + "import \"@core/table\";\n" + goodPoints + goodSteps + goodRun,
	})
	maps.Copy(want, map[string]string{
		"packages/p/good.sensitivity.ts": "ran", "packages/p/red.sensitivity.ts": "failing",
		"packages/p/aliased.sensitivity.ts": "not-run", "packages/own/aliased.sensitivity.ts": "failing",
	})
	f := realUnits(t, []string{""}, files)
	got := campaignCall{campaignFixture: f, scope: adapterkit.Scope{{Path: "src/fees.ts"}}, budget: 5 * time.Minute}.run(t)
	got.wantTargets(t, want)
	got.wantReason(t, "packages/p/aliased.sensitivity.ts", "config", "@core/table")
	got.wantReason(t, "packages/own/aliased.sensitivity.ts", "load", "@core/table")
	for name, r := range refusals {
		got.wantReason(t, "src/"+name+".sensitivity.ts", r.reason...)
	}
	own, nested := len(got.measured("src/good.sensitivity.ts")), len(got.measured("packages/p/good.sensitivity.ts"))
	if own != 4 || nested != 4 || len(got.Measurements) != 8 {
		t.Errorf("%d and %d measurements of %d are of the sound declarations, want 4 and 4 of 8", own, nested, len(got.Measurements))
	}
}

func TestCampaignPairsByNameWithRealVitest(t *testing.T) {
	t.Parallel()
	f := realUnits(t, []string{""}, scanUnit("", scanConfigTS, map[string]string{
		"src/fees.sensitivity.ts":    oneDay.source(t, fromSrc, "  return { fee: fee(p.days, 2, \"USD\") };"),
		"checks/fees.sensitivity.ts": oneDay.source(t, fromChecks, "  return { fee: fee(p.days, 2, \"USD\") };"),
	}), "@vitest/coverage-v8")
	got := campaignCall{campaignFixture: f, scope: adapterkit.Scope{{Path: "src/fees.ts"}}, budget: time.Minute}.run(t)
	got.wantTargets(t, map[string]string{"src/fees.sensitivity.ts": "ran"})
	if x := got.targets["src/fees.sensitivity.ts"]; x.FoundBy != "name" || x.StepsRun != 2 {
		t.Errorf("%+v, want both steps of a declaration found by name", x)
	}
}
