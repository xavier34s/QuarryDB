package quarrydb

import (
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/fts"
)

// fulltext_termstream.go provides a cross-chunk iterator over a single term's
// postings, used by the phrase zig-zag merge. The BM25 bag-of-words scan still
// streams chunks inline in fulltext_search.go (it never seeks); the phrase merge
// needs several terms advancing in lockstep by IntDocID, which is what termStream
// gives: ascending docIDs across all of a term's chunks, with chunk-skipping seek
// and lazy position decoding.

// termStream walks every posting of one term across its chunks, in ascending
// IntDocID. Not safe for concurrent use — one per term per query.
type termStream struct {
	cur    *btree.Cursor
	term   string
	prefix []byte // postingsTermPrefix(term): bounds the cursor to this term
	keyBuf []byte // scratch for seek keys

	it    fts.ChunkIterator
	docID uint64
	tf    uint32
	valid bool
	err   error
}

// newTermStream opens a stream over term's postings. A stream over a term with
// no postings is valid but immediately exhausted (valid()==false).
func newTermStream(tx *btree.ReadTx, ns *btree.Namespace, term string) *termStream {
	ts := &termStream{
		cur:    tx.NewCursor(ns),
		term:   term,
		prefix: postingsTermPrefix(nil, term),
	}
	if err := ts.cur.Seek(ts.prefix); err != nil {
		ts.err = err
		return ts
	}
	ts.loadChunk()
	return ts
}

// onTerm reports whether the cursor is positioned on a chunk of this stream's
// term (vs. having walked past it into the next term / end of namespace).
func (ts *termStream) onTerm() bool {
	if !ts.cur.Valid() {
		return false
	}
	key, err := ts.cur.Key()
	if err != nil {
		ts.err = err
		return false
	}
	return len(key) >= len(ts.prefix) && string(key[:len(ts.prefix)]) == string(ts.prefix)
}

// loadChunk builds an iterator over the chunk the cursor currently sits on and
// advances it to the first document. If the cursor is past this term, the stream
// becomes exhausted.
func (ts *termStream) loadChunk() {
	for {
		if ts.err != nil || !ts.onTerm() {
			ts.valid = false
			return
		}
		val, err := ts.cur.Value()
