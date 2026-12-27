package adapterkit

import (
	"math/rand/v2"
	"slices"
	"time"
)

const MinShare = 5 * time.Second

// Shares splits the time until a deadline between targets. Each share is computed when its target
// starts, so time an earlier target left unused is divided between the rest.
type Shares[T any] struct {
	pending  []T
	dropped  []T
	deadline time.Time
	now      func() time.Time
	rng      *rand.Rand
	near     func(T) bool
	// First, if set, picks the targets that run before the others. It has no say in which targets get a
	// share.
	First func(T) bool
}

// NewShares takes near to pick the targets that run first when the time cannot hold them all.
func NewShares[T any](targets []T, near func(T) bool, deadline time.Time, seed uint64, now func() time.Time) *Shares[T] {
	return &Shares[T]{
		pending:  append([]T(nil), targets...),
		deadline: deadline,
		now:      now,
		rng:      rand.New(rand.NewPCG(seed, 0)),
		near:     near,
	}
}

func (s *Shares[T]) Next() (target T, share time.Duration, ok bool) {
	left := max(s.deadline.Sub(s.now()), 0)
	if fit := int(left / MinShare); fit < len(s.pending) {
		// Without the shuffle, the last targets listed would be dropped by every short campaign.
		s.rng.Shuffle(len(s.pending), func(i, j int) {
			s.pending[i], s.pending[j] = s.pending[j], s.pending[i]
		})
		near, far := []T{}, []T{}
		for _, t := range s.pending {
			if s.near(t) {
				near = append(near, t)
			} else {
				far = append(far, t)
			}
		}
		s.pending = append(near, far...)
		s.dropped = append(s.dropped, s.pending[fit:]...)
		s.pending = s.pending[:fit]
	}
	if s.First != nil {
		slices.SortStableFunc(s.pending, func(a, b T) int {
			switch first := s.First(a); {
			case first == s.First(b):
				return 0
			case first:
				return -1
			}
			return 1
		})
	}
	if len(s.pending) == 0 {
		return target, 0, false
	}
	share = left / time.Duration(len(s.pending))
	target, s.pending = s.pending[0], s.pending[1:]
	return target, share, true
}

// Dropped lists the targets that got no share. It is complete once Next has returned false.
func (s *Shares[T]) Dropped() []T {
	return s.dropped
}
