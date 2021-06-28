package qplanner

import (
	"bytes"
	"fmt"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// CanonicalKeyDedupIter removes duplicate document emissions that result
// from scanning a single-field multi-key (array-valued) index against
// multiple bounds or a range bound. For each document, only the hit
// whose key matches the canonical representative of the doc's in-bounds
// values is emitted; all other hits for the same doc are skipped.
//
// "Canonical" = minimum encoded value in forward scans, maximum in
// reverse scans. This is the first hit the cursor will encounter for
// the doc, so we emit on the first hit and skip the rest.
//
// Memory: O(1). No per-doc state survives between Next() calls.
//
// Prerequisites:
//   - Source must be a FetchIter (or anything that populates
//     Plan.DocParsed) so the parsed document is available without an
//     extra fetch.
//   - Source must emit keys in the form (indexField, docId), the
//     standard quarrydb index layout for a single-field index.
//
// Limitations:
//   - Correct only for single-field indexes. Compound indexes must not
//     be wrapped with this iterator — the caller (planner) is
//     responsible for gating by len(IndexInfo.FieldPaths) == 1. For
//     compound cases the planner emits no dedup wrap and consumers
//     dedup at the boundary via DocDedup driven by the multiKey return
//     value of Iterator.Next.
type CanonicalKeyDedupIter struct {
	Source    Iterator
	Plan      *Plan
	Bounds    query.Bounds
	FieldPath []string // path of the multi-key field (e.g. ["tags"] or ["meta", "labels"])
	Reverse   bool     // match IndexIter.Reverse (physical scan direction)

	// FieldReverse is the index field's declared reverse flag. When true the
	// index stores the field bitwise-inverted, so fieldVal (sliced from the
	// stored key) and it.Bounds are both in the inverted (stored) byte space.
	// Array elements are then re-encoded inverted before comparison so the
	// canonical-element selection happens in the same space the cursor walks.
	FieldReverse bool

	// Sparse mirrors the index's Sparse flag: a missing leaf then has no entry
	// and must not be elected canonical.
	Sparse bool

	// Bounds are the SCAN bounds — padded for full keys exactly as IndexIter
	// walks them — and an element is tested as the least key it can have,
	// enc(elem)‖0x01 (every real suffix starts with a type tag or docId byte
	// >= 0x01). That makes membership exact under the escape continuation
	// (enc(v) is a prefix of enc(v‖"\x00…")) in both byte spaces, and, more
	// importantly, a SUBSET of what the scan yields: an element elected
	// canonical here is always an entry the scan emits. Testing the bare
	// encoding against unpadded bounds admitted continuation elements the
	// padded scan skips, so the doc was elected on an entry never seen and
	// dropped — or, with the continuation on the other side, emitted twice.

	keyBuf []byte          // reusable encode buffer for min/max comparison
	best   []byte          // reusable buffer for the canonical element
	leaves []anyenc.Leaf   // scratch: the field path's leaf set
	vals   []*anyenc.Value // scratch: the election candidates (elements)
	wholes []*anyenc.Value // scratch: the doc's whole-array entries
}

func (it *CanonicalKeyDedupIter) Next() (key []byte, docId []byte, multiKey bool, err error) {
	for {
		// Read upstream's multiKey but don't propagate it: this iterator's
		// contract is that emitted entries are unique-by-docId, so we
		// always return multiKey=false. Upstream may flag entries
		// multiKey=true (e.g. IndexIter on a multi-key index); we filter
		// the duplicates so the consumer sees a clean unique stream.
		key, docId, _, err = it.Source.Next()
		if err != nil || docId == nil {
			return nil, nil, false, err
		}

		// Strip docId suffix to get the field-value portion of the key.
		if len(key) < len(docId) {
			return key, docId, false, nil // defensive; shouldn't happen
		}
		fieldVal := key[:len(key)-len(docId)]
