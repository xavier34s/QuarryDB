package aggregate

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"slices"
	"strconv"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

// SortStage is the blocking in-pipeline $sort over synthesized documents
// (stored-document sorts are pushed down to the access plan instead).
//
// It mirrors qplanner.SortIter's packed-arena design, but each entry carries
// the full marshaled document after its sort-key tuple — rows here no longer
// correspond to stored docIds. With TopK > 0 (a following $skip/$limit was
// folded in by Build) a max-heap keeps only the smallest K entries: a losing
// row is built in the arena's spare tail and truncated away — zero retained
// bytes — and a fragmentation guard re-packs the arena when dead bytes from
// evictions exceed live data, keeping the high-water mark O(K).
//
// Stability: the full sort uses slices.SortStableFunc over insertion-ordered
// entries; the top-K path appends a row sequence number to each key, which
// both totals the order (deterministic heap eviction: of equal keys the
// earliest rows survive) and makes the final sort stable by construction.
type SortStage struct {
	Src  Stage
	Spec SortSpec
	TopK int

	arena     []byte
	entries   []sortEntry
	liveBytes int
	order     []int // compaction scratch
	seq       uint32

	built bool
	p     anyenc.Parser
	idx   int
}

type sortEntry struct {
	off    uint32
	keyLen uint32 // sort-key tuple (+ seq suffix in TopK mode)
	docLen uint32 // marshaled document length (follows the key)
}

const sortEntryOverhead = 12 // approximate per-entry slab cost for MemAccount

func (s *SortStage) Next(ctx *Ctx) (*anyenc.Value, error) {
	if !s.built {
		if err := s.collectAndSort(ctx); err != nil {
			return nil, err
		}
		s.built = true
	}
	if s.idx >= len(s.entries) {
		return nil, nil
	}
	// Row owner on the output side: one reset per emitted row; the emitted
	// document itself is owned by the stage parser (invalidated next emit).
	ctx.RowArena.Reset()
	e := s.entries[s.idx]
	s.idx++
	start := e.off + e.keyLen
	return s.p.Parse(s.arena[start : start+e.docLen])
}

func (s *SortStage) collectAndSort(ctx *Ctx) error {
	cmpEntry := func(a, b sortEntry) int {
		return bytes.Compare(
			s.arena[a.off:a.off+a.keyLen],
			s.arena[b.off:b.off+b.keyLen],
		)
	}

	for rows := 1; ; rows++ {
		v, err := s.Src.Next(ctx)
		if err != nil {
			return err
		}
		if v == nil {
			break
		}
		if rows%ctxCheckEvery == 0 {
			if cerr := ctx.Context.Err(); cerr != nil {
				return cerr
			}
		}

		// Build the candidate (key tuple [+seq] + marshaled doc) in the
		// arena's spare tail without committing it.
		prevLen := len(s.arena)
