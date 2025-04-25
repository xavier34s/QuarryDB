package quarrydb

import (
	"math/bits"
	"sync"

	"github.com/xavier34s/QuarryDB/v2/internal/fts"
)

// fulltext_prefix.go scores prefix clauses — foo*, "foo bar"*, ^foo* — as ONE
// term whose postings are the merged postings of every vocabulary completion
// of the stem (what SQLite FTS5 does with a prefix token). Per document the
// completions' term frequencies add up, and the IDF comes from the number of
// documents holding any completion, so a rare completion never outweighs a
// common one and a document is scored once per clause, not once per matching
// completion. The merge needs the completions' postings walked in full, which
// is why a prefix clause has no probe form (detectFtsQuery drops the probe).

// scorePrefix scores (or tombstones) a prefix group: a bare stem as the merged
// term, a phrase-prefix or an anchored stem through the positional variant.
func (e *ftsExec) scorePrefix(g ftsClauseGroup, reqBit uint64, tomb bool) error {
	if len(g.terms) > 0 || g.anchored {
		return e.scorePhrasePrefix(g, reqBit, tomb)
	}
	if tomb {
		// Exclusion needs no merge: every in-scope posting of every completion
		// tombstones its document.
		return e.walkCompletions(g.stem, func(it fts.ChunkIterator, docID uint64) error {
			if _, ok := e.postingTF(it); ok {
				e.acc.markTomb(docID)
			}
			return nil
		})
	}
	return e.scorePrefixUnion(g.stem, reqBit)
}

// scorePrefixUnion scores a bare prefix clause: one pass over the completions'
// postings sums the per-field term frequencies per document into a dense
// table, then every document in it is scored once with the merged IDF. The IDF
// counts every document holding a completion, in scope or not — corpus-wide
// like a plain term's, so a scoped prefix ranks as the unscoped one restricted
// to the matching fields — in a bit set over IntDocID; only in-scope documents
// take a table slot.
func (e *ftsExec) scorePrefixUnion(stem string, reqBit uint64) error {
	tab := ftsGetDocTable()
	defer ftsPutDocTable(tab)
	// Unscoped, every posting takes a slot and the table is the count.
	var seen *ftsDocBits
	if e.scoped {
		var err error
		if seen, err = e.docBits(); err != nil {
			return err
		}
		defer ftsPutDocBits(seen)
	}
	nf := e.nFields
	tfs := tab.aux[:0] // per slot: nf per-field TF sums
	err := e.walkCompletions(stem, func(it fts.ChunkIterator, docID uint64) error {
		if e.scoped {
			seen.set(docID)
		}
		mask := it.FieldMask() & e.scope // scope is every field when unscoped
		if mask == 0 {
			return nil
		}
		slot, inserted := tab.insert(docID)
		if inserted {
			for i := 0; i < nf; i++ {
				tfs = append(tfs, 0)
			}
		}
		row := tfs[slot*nf : (slot+1)*nf]
		for m := mask; m != 0; m &= m - 1 {
			f := bits.TrailingZeros64(m)
			row[f] += it.FieldTF(f)
		}
		return nil
	})
	tab.aux = tfs
	if err != nil {
		return err
	}
	n := tab.len()
	if n == 0 {
		return nil
	}
	df := uint64(n)
	if seen != nil {
		df = seen.count()
	}
	idf := e.idf(df)
	for slot := 0; slot < n; slot++ {
		docID := tab.ids[slot]
		tf := e.fieldsTF(tfs[slot*nf : (slot+1)*nf])
		dl, derr := e.docLen(docID)
		if derr != nil {
