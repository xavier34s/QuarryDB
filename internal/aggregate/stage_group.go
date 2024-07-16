package aggregate

import (
	"unsafe"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

var nullValue = anyenc.MustParseJson(`null`)

// groupRec is one group's state: the key's span in GroupStage.keyBuf and the
// group's accumulator instances.
type groupRec struct {
	keyOff, keyLen uint32
	accs           []Accumulator
}

// GroupStage implements $group: a blocking hash aggregation.
//
// Group keys are the marshaled anyenc bytes of the key expression (missing →
// null, Mongo semantics); the byte encoding is canonical, so byte equality is
// value equality. Lookups are alloc-free (map[string]X with a string(bytes)
// conversion the compiler elides); new keys are interned into a grow-only
// buffer with unsafe.String map keys (the query.In pattern). Group states
// live in one slab slice in first-seen order, which is also the emit order
// (unspecified for callers).
type GroupStage struct {
	Src    Stage
	Spec   GroupSpec
	Limits Limits

	factories []accFactory

	idx    map[string]uint32
	groups []groupRec
	keyBuf []byte

	scratch   []byte
	keyParser anyenc.Parser

	built bool
	emit  int
}

func newGroupStage(src Stage, spec GroupSpec, limits Limits) *GroupStage {
	return &GroupStage{
		Src:       src,
		Spec:      spec,
		Limits:    limits,
		factories: makeAccFactories(spec.Accums, limits),
		idx:       make(map[string]uint32),
	}
}

func (s *GroupStage) Next(ctx *Ctx) (*anyenc.Value, error) {
	if !s.built {
		if err := s.drain(ctx); err != nil {
			return nil, err
		}
		s.built = true
	}
	if s.emit >= len(s.groups) {
		return nil, nil
	}
	// The stage is the row owner on its output side: one reset per emitted row.
