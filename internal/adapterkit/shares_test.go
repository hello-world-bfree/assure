package adapterkit

import (
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

const leastShare = 5 * time.Second

type shareTarget struct{ path, name string }

// shareTargets are distinct, but their names repeat across paths.
func shareTargets(minimum, maximum int) *rapid.Generator[[]shareTarget] {
	var all []shareTarget
	for _, p := range []string{"a_test.go", "b_test.go", "c/a_test.go", "d_test.go"} {
		for _, n := range []string{"FuzzX", "TestY", "TestZ"} {
			all = append(all, shareTarget{p, n})
		}
	}
	return rapid.Custom(func(t *rapid.T) []shareTarget {
		return rapid.Permutation(all).Draw(t, "order")[:rapid.IntRange(minimum, maximum).Draw(t, "count")]
	})
}

func compareTargets(a, b shareTarget) int {
	return slices.Compare([]string{a.path, a.name}, []string{b.path, b.name})
}

// shareBudget favors the edges of the 5-second rule: exactly k minimum shares and a nanosecond to
// either side, for k up to one more than the number of targets. A k of zero or less is a deadline
// that has passed.
func shareBudget(targets int) *rapid.Generator[time.Duration] {
	edge := rapid.Custom(func(t *rapid.T) time.Duration {
		k := rapid.OneOf(rapid.Just(targets), rapid.IntRange(-2, targets+1)).Draw(t, "minimum shares")
		return time.Duration(k)*leastShare + rapid.SampledFrom([]time.Duration{-1, 0, 1}).Draw(t, "off by")
	})
	between := rapid.Map(rapid.Int64Range(-int64(time.Minute), int64(10*time.Minute)), func(n int64) time.Duration { return time.Duration(n) })
	return rapid.OneOf(edge, edge, between)
}

func usedWithin(share time.Duration) *rapid.Generator[time.Duration] {
	return rapid.OneOf(
		rapid.SampledFrom([]time.Duration{0, 1, share - 1, share, share}),
		rapid.Map(rapid.Int64Range(0, int64(share)), func(n int64) time.Duration { return time.Duration(n) }),
	)
}

type fakeClock struct{ at time.Time }

func (c *fakeClock) now() time.Time { return c.at }

type grant struct {
	target shareTarget
	share  time.Duration
}

func alike(shareTarget) bool { return false }

// nearTargets marks any number of the targets as near the scope, from none to all.
func nearTargets(targets []shareTarget) *rapid.Generator[map[shareTarget]bool] {
	return rapid.Custom(func(t *rapid.T) map[shareTarget]bool {
		near := map[shareTarget]bool{}
		count := rapid.IntRange(0, len(targets)).Draw(t, "near count")
		for _, target := range rapid.Permutation(targets).Draw(t, "near first")[:count] {
			near[target] = true
		}
		return near
	})
}

// spend runs the scheduler to the end. use says how long each target takes.
func spend(targets []shareTarget, near func(shareTarget) bool, budget time.Duration, seed uint64, use func(left, share time.Duration) time.Duration) (grants []grant, lefts []time.Duration, dropped []shareTarget) {
	clock := &fakeClock{time.Unix(1_700_000_000, 0)}
	deadline := clock.at.Add(budget)
	s := NewShares(targets, near, deadline, seed, clock.now)
	for range len(targets) + 1 {
		left := deadline.Sub(clock.at)
		target, share, ok := s.Next()
		if !ok {
			break
		}
		grants, lefts = append(grants, grant{target, share}), append(lefts, left)
		clock.at = clock.at.Add(use(left, share))
	}
	return grants, lefts, s.Dropped()
}

func checkPartition(t *rapid.T, targets []shareTarget, grants []grant, dropped []shareTarget) {
	t.Helper()
	seen := slices.Clone(dropped)
	for _, g := range grants {
		seen = append(seen, g.target)
	}
	want := slices.Clone(targets)
	slices.SortFunc(seen, compareTargets)
	slices.SortFunc(want, compareTargets)
	if !slices.Equal(seen, want) {
		t.Fatalf("granted %v and dropped %v, want each of %v in exactly one of them; a target in neither is missing from the report, and one in both is reported as run and not run", grants, dropped, targets)
	}
}

func TestSharesStayWithinTheBudgetAndPassOnUnusedTime(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		targets := shareTargets(0, 12).Draw(t, "targets")
		original := slices.Clone(targets)
		isNear := nearTargets(targets).Draw(t, "near")
		near := func(target shareTarget) bool { return isNear[target] }
		budget := shareBudget(len(targets)).Draw(t, "budget")
		var used time.Duration
		grants, lefts, dropped := spend(targets, near, budget, campaignSeed().Draw(t, "seed"), func(_, share time.Duration) time.Duration {
			u := usedWithin(share).Draw(t, "used")
			used += u
			return u
		})

		keep := min(len(targets), max(int(budget/leastShare), 0))
		if len(grants) != keep {
			t.Fatalf("%d of %d targets ran in %s, want %d: as many as fit at 5s each", len(grants), len(targets), budget, keep)
		}
		for i, g := range grants {
			if g.share < leastShare {
				t.Fatalf("target %d got %s, want at least 5s", i, g.share)
			}
			if want := lefts[i] / time.Duration(keep-i); g.share != want {
				t.Fatalf("target %d of %d got %s with %s left, want %s: the time left, divided evenly between the targets that have not started", i, keep, g.share, lefts[i], want)
			}
		}
		if keep == len(targets) {
			for i, g := range grants {
				if g.target != original[i] {
					t.Fatalf("target %d was %v, want %v: targets that all fit run in the order they were listed, near or not", i, g.target, original[i])
				}
			}
		}
		if len(grants) > 0 && used > budget {
			t.Fatalf("targets that kept to their shares used %s of a %s budget", used, budget)
		}
		checkPartition(t, original, grants, dropped)
		if !slices.Equal(targets, original) {
			t.Fatalf("the caller's targets became %v, were %v", targets, original)
		}
	})
}

// A target can overrun its share while a failure shrinks, so time can run short partway.
func TestSharesAfterAnOverrun(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		targets := shareTargets(1, 12).Draw(t, "targets")
		budget := shareBudget(len(targets)).Draw(t, "budget")
		grants, lefts, dropped := spend(targets, alike, budget, campaignSeed().Draw(t, "seed"), func(left, share time.Duration) time.Duration {
			remaining := shareBudget(len(targets)).Draw(t, "left after target")
			return max(left-remaining, 0)
		})
		waiting := len(targets)
		for i, g := range grants {
			waiting = min(waiting, int(lefts[i]/leastShare))
			if waiting == 0 || g.share < leastShare || g.share != lefts[i]/time.Duration(waiting) {
				t.Fatalf("target %d got %s with %s left and room for %d targets, want an even split of at least 5s", i, g.share, lefts[i], waiting)
			}
			waiting--
		}
		checkPartition(t, targets, grants, dropped)
	})
}

func TestNextStaysDoneAfterTheLastTarget(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		targets := shareTargets(0, 6).Draw(t, "targets")
		clock := &fakeClock{time.Unix(1_700_000_000, 0)}
		s := NewShares(targets, alike, clock.at.Add(shareBudget(len(targets)).Draw(t, "budget")), 1, clock.now)
		var grants []grant
		for range len(targets) + 3 {
			if target, share, ok := s.Next(); ok {
				grants = append(grants, grant{target, share})
			}
		}
		checkPartition(t, targets, grants, s.Dropped())
	})
}

func TestShortBudgetKeepsASubsetChosenByTheSeed(t *testing.T) {
	const seeds = 200
	rapid.Check(t, func(t *rapid.T) {
		targets := shareTargets(2, 8).Draw(t, "targets")
		allNear := rapid.Bool().Draw(t, "all near")
		equal := func(shareTarget) bool { return allNear }
		fit := rapid.IntRange(1, len(targets)-1).Draw(t, "fit")
		budget := time.Duration(fit)*leastShare + rapid.SampledFrom([]time.Duration{0, 1, leastShare - 1}).Draw(t, "extra")
		first := campaignSeed().Draw(t, "first seed")
		full := func(_, share time.Duration) time.Duration { return share }
		kept := map[shareTarget]int{}
		for i := range uint64(seeds) {
			grants, _, dropped := spend(targets, equal, budget, first+i, full)
			again, _, droppedAgain := spend(targets, equal, budget, first+i, full)
			if !slices.Equal(grants, again) || !slices.Equal(dropped, droppedAgain) {
				t.Fatalf("seed %d kept %v and then %v; one seed must choose one subset", first+i, grants, again)
			}
			for _, g := range grants {
				kept[g.target]++
			}
		}
		// A uniform choice leaves a target always or never kept with probability below (7/8)^200.
		for _, target := range targets {
			if n := kept[target]; n == 0 || n == seeds {
				t.Fatalf("%v was kept by %d of %d seeds with room for %d of %d targets; every target must be dropped by some seeds and kept by others", target, n, seeds, fit, len(targets))
			}
		}
	})
}

// firstShort is the number of targets that had run when the time first could not hold the rest.
func firstShort(targets int, lefts []time.Duration) int {
	for i, left := range lefts {
		if int(left/leastShare) < targets-i {
			return i
		}
	}
	return len(lefts)
}

// While everything fits, a far target can run before a near one, so the order matters only from the
// moment time is short.
func TestNearTargetsRunBeforeFarOnesWhenTimeIsShort(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		targets := shareTargets(1, 12).Draw(t, "targets")
		isNear := nearTargets(targets).Draw(t, "near")
		near := func(target shareTarget) bool { return isNear[target] }
		budget := shareBudget(len(targets)).Draw(t, "budget")
		seed := campaignSeed().Draw(t, "seed")
		overruns := rapid.Bool().Draw(t, "overruns")
		var spent []time.Duration
		grants, lefts, dropped := spend(targets, near, budget, seed, func(left, share time.Duration) time.Duration {
			u := share
			if overruns {
				u = max(left-shareBudget(len(targets)).Draw(t, "left after target"), 0)
			}
			spent = append(spent, u)
			return u
		})
		replay := func(seed uint64) ([]grant, []shareTarget) {
			i := 0
			grants, _, dropped := spend(targets, near, budget, seed, func(_, _ time.Duration) time.Duration {
				i++
				return spent[min(i, len(spent))-1]
			})
			return grants, dropped
		}
		if again, droppedAgain := replay(seed); !slices.Equal(grants, again) || !slices.Equal(dropped, droppedAgain) {
			t.Fatalf("seed %d gave %v and then %v; one seed and the same timing must give one result", seed, grants, again)
		}
		// How many targets run depends on the timing alone, so it holds for every seed.
		short := firstShort(len(targets), lefts)
		for i := range uint64(20) {
			grants, dropped := replay(seed + i)
			checkPartition(t, targets, grants, dropped)
			checkNearFirst(t, grants[short:], dropped, near)
		}
	})
}

// checkNearFirst takes the grants made since time first ran short.
func checkNearFirst(t *rapid.T, grants []grant, dropped []shareTarget, near func(shareTarget) bool) {
	t.Helper()
	var far []shareTarget
	for _, g := range grants {
		if !near(g.target) {
			far = append(far, g.target)
		} else if len(far) > 0 {
			t.Fatalf("with time short, %v ran before %v, which is near the scope; grants %v", far, g.target, grants)
		}
	}
	if i := slices.IndexFunc(dropped, near); i >= 0 && len(far) > 0 {
		t.Fatalf("with time short, %v ran while %v, which is near the scope, was dropped; grants %v", far, dropped[i], grants)
	}
}

// The first shortage leaves near and far targets waiting together. The first target then overruns, and
// what is left holds only some of the near ones.
func TestNearTargetsStayFirstWhenTimeRunsShortAgain(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		targets := shareTargets(5, 12).Draw(t, "targets")
		nearCount := rapid.IntRange(3, len(targets)-2).Draw(t, "near count")
		nearOnes := rapid.Permutation(targets).Draw(t, "near first")[:nearCount]
		near := func(target shareTarget) bool { return slices.Contains(nearOnes, target) }
		fit := rapid.IntRange(nearCount+1, len(targets)-1).Draw(t, "fit")
		fitAfter := rapid.IntRange(1, nearCount-2).Draw(t, "fit after the overrun")
		first := campaignSeed().Draw(t, "first seed")
		for i := range uint64(20) {
			overrun := false
			grants, _, dropped := spend(targets, near, time.Duration(fit)*leastShare, first+i, func(left, share time.Duration) time.Duration {
				if overrun {
					return share
				}
				overrun = true
				return left - time.Duration(fitAfter)*leastShare
			})
			checkPartition(t, targets, grants, dropped)
			if len(grants) != 1+fitAfter {
				t.Fatalf("%d targets ran, want 1 and then the %d that still fit", len(grants), fitAfter)
			}
			checkNearFirst(t, grants, dropped, near)
		}
	})
}

func TestShortBudgetVariesTheChoiceAmongEquals(t *testing.T) {
	const seeds = 200
	rapid.Check(t, func(t *rapid.T) {
		targets := shareTargets(2, 8).Draw(t, "targets")
		isNear := nearTargets(targets).Draw(t, "near")
		near := func(target shareTarget) bool { return isNear[target] }
		fit := rapid.IntRange(1, len(targets)-1).Draw(t, "fit")
		first := campaignSeed().Draw(t, "first seed")
		kept := map[shareTarget]int{}
		for i := range uint64(seeds) {
			grants, _, _ := spend(targets, near, time.Duration(fit)*leastShare, first+i, func(_, share time.Duration) time.Duration { return share })
			for _, g := range grants {
				kept[g.target]++
			}
		}
		for _, target := range targets {
			n := kept[target]
			always, never := near(target) && fit >= len(isNear), !near(target) && fit <= len(isNear)
			switch {
			case always && n != seeds:
				t.Fatalf("%v is near the scope and was kept by %d of %d seeds, though all %d near targets fit in %d places", target, n, seeds, len(isNear), fit)
			case never && n != 0:
				t.Fatalf("%v is far from the scope and was kept by %d of %d seeds, though %d near targets fill all %d places", target, n, seeds, len(isNear), fit)
			// A uniform choice leaves a target always or never kept with probability below (7/8)^200.
			case !always && !never && (n == 0 || n == seeds):
				t.Fatalf("%v (near: %t) was kept by %d of %d seeds, with %d near targets of %d and %d places; it competes with its equals, so some seeds must keep it and others drop it", target, near(target), n, seeds, len(isNear), len(targets), fit)
			}
		}
	})
}
