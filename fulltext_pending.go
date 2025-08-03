package quarrydb

import (
	"errors"
	"slices"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/fts"
)

// fulltext_pending.go implements the per-transaction write-back buffer for the
// full-text index. Instead of read-modify-writing a postings chunk (and the
// vocab df) for every term of every document, the maintenance path accumulates
// postings adds/removes and df deltas in memory for the whole write tx, then
// flushes each TOUCHED chunk/term to the B-tree exactly once at commit, in
// sorted key order (for B-tree locality). A batch of N docs that all contain
// "the" thus rewrites the "the" chunk once, not N times.
//
// The buffer is WRITER-OWNED: it is mutated only by the single writer (the
// btree write lock is held for the whole tx), reset at tx start, and flushed at
// commit — mirroring the range-index sketch lifecycle. See docs/fts/DESIGN.md.

// posSpan references a run inside one of ftsPending's arenas (offset/length
// instead of a slice, so arena growth never invalidates buffered entries).
type posSpan struct {
	off uint32
	n   uint32
}

// pendingAdd is a buffered posting insertion: the global positions span, the
// FieldMask, and the per-occupied-field TF span (both in their arenas).
type pendingAdd struct {
	pos  posSpan // positions in posArena
	mask uint64  // FieldMask
	tf   posSpan // per-set-bit TFs in tfArena
}

// pendingChunk holds the in-memory mutations for one (term, chunkID) posting
// chunk within a write tx.
type pendingChunk struct {
	term    string
	chunkID uint64
	adds    map[uint64]pendingAdd // IntDocID -> buffered posting
	dels    map[uint64]struct{}   // IntDocIDs to remove
}

// ftsPending is the per-tx accumulator for one full-text index.
type ftsPending struct {
	chunks   map[string]*pendingChunk // key = string(postingsKey(term, chunkID))
	vocab    map[string]int64         // term -> df delta
	count    int                      // buffered posting ops (adds+dels), for the spill cap
	posArena []uint32                 // all buffered positions, addressed by posSpan
	tfArena  []uint32                 // all buffered per-field TFs, addressed by posSpan
	free     []*pendingChunk          // recycled pendingChunks (maps cleared, capacity kept)
}

// ftsSpillPostings bounds the buffer's RAM: once this many posting ops are
// buffered, the accumulator is flushed to the B-tree mid-tx (safe — same tx,
// just written earlier) so a single huge batch can't grow the buffer without
// bound. ~200k postings ≈ a few MB of buffered positions.
const ftsSpillPostings = 200_000

// ftsPendingShrink: if the chunks map grew past this after a big batch, drop it
// on reset so a one-off bulk load doesn't pin large map capacity for the life of
// the writer.
const ftsPendingShrink = 4096

func (p *ftsPending) empty() bool {
	return len(p.chunks) == 0 && len(p.vocab) == 0
}

func (p *ftsPending) reset() {
	if len(p.chunks) > ftsPendingShrink {
		p.chunks = nil // release capacity back to GC after a bulk load
		p.free = nil
	} else if p.chunks != nil {
		// Recycle the pendingChunks: clear their maps but keep capacity, so
		// steady-state write transactions allocate no per-chunk state at all.
		for _, pc := range p.chunks {
			clear(pc.adds)
			clear(pc.dels)
			p.free = append(p.free, pc)
		}
		clear(p.chunks)
	}
	if len(p.vocab) > ftsPendingShrink {
		p.vocab = nil
	} else if p.vocab != nil {
		clear(p.vocab)
	}
	if cap(p.posArena) > ftsSpillPostings*4 {
		p.posArena = nil // don't pin a giant arena after a bulk load
	} else {
		p.posArena = p.posArena[:0]
	}
	if cap(p.tfArena) > ftsSpillPostings*4 {
		p.tfArena = nil
	} else {
		p.tfArena = p.tfArena[:0]
	}
	p.count = 0
}

// getChunk pops a recycled pendingChunk or makes a fresh one.
func (p *ftsPending) getChunk() *pendingChunk {
	if n := len(p.free); n > 0 {
		pc := p.free[n-1]
		p.free = p.free[:n-1]
		return pc
	}
	return &pendingChunk{}
}

// positions resolves a buffered positions span to its arena slice.
func (p *ftsPending) positions(s posSpan) []uint32 {
	return p.posArena[s.off : s.off+s.n : s.off+s.n]
}

// fieldTFs resolves a buffered per-field-TF span to its arena slice.
func (p *ftsPending) fieldTFs(s posSpan) []uint32 {
	return p.tfArena[s.off : s.off+s.n : s.off+s.n]
}

// maybeSpill flushes the buffer mid-transaction if it has grown past the RAM cap.
