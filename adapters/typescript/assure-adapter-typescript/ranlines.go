package main

import (
	"maps"
	"math"
	"slices"
)

// ranLines lists the lines that ran inside functions. Lines that run when a module is imported do not
// count, or a test would reach every file it imports.
func ranLines(f istanbulFile) []int {
	ran := map[int]bool{}
	var bodies []istanbulRange
	for id, fn := range f.FnMap {
		if f.F[id] == 0 {
			continue
		}
		bodies = append(bodies, fn.Loc)
		for l := fn.Decl.Start.Line; l <= fn.Loc.Start.Line; l++ {
			ran[l] = true
		}
	}
	// A line inside nested statements belongs to the shortest one, so the body of a branch not taken
	// does not count as run because its "if" was.
	type owner struct {
		length int
		ran    bool
	}
	owners := map[int]owner{}
	for id, st := range f.StatementMap {
		hit := f.S[id] > 0 && slices.ContainsFunc(bodies, func(b istanbulRange) bool { return b.contains(st) })
		if hit {
			ran[st.Start.Line] = true
		}
		length := st.End.Line - st.Start.Line
		for l := st.Start.Line; l <= st.End.Line; l++ {
			o, owned := owners[l]
			switch {
			case !owned || length < o.length:
				owners[l] = owner{length, hit}
			case length == o.length:
				owners[l] = owner{length, hit || o.ran}
			}
		}
	}
	for l, o := range owners {
		if o.ran {
			ran[l] = true
		}
	}
	return slices.Sorted(maps.Keys(ran))
}

func (r istanbulRange) contains(o istanbulRange) bool {
	return !o.Start.before(r.Start, 0) && !r.End.before(o.End, math.MaxInt)
}

// before compares positions, reading a missing column as open.
func (p istanbulPos) before(o istanbulPos, open int) bool {
	column := func(c *int) int {
		if c == nil {
			return open
		}
		return *c
	}
	return p.Line < o.Line || p.Line == o.Line && column(p.Column) < column(o.Column)
}
