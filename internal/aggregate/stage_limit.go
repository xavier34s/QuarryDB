package aggregate

import (
	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

// SkipStage drops the first N upstream rows.
type SkipStage struct {
	Src     Stage
	N       int
	skipped int
}

func (s *SkipStage) Next(ctx *Ctx) (*anyenc.Value, error) {
	for s.skipped < s.N {
		v, err := s.Src.Next(ctx)
		if v == nil || err != nil {
			return nil, err
		}
		s.skipped++
	}
	return s.Src.Next(ctx)
}

func (s *SkipStage) Close() { s.Src.Close() }

func (s *SkipStage) String() string { return SkipSpec{N: s.N}.String() }

// LimitStage emits at most N rows and stops pulling upstream afterwards.
type LimitStage struct {
	Src     Stage
	N       int
	emitted int
}
