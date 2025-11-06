package fts

import (
	"encoding/binary"
	"errors"
	"math/bits"
	"slices"
)

// Postings chunk format (the value stored at fts:postings key Tuple(term, chunkID)):
//
//	[ version : 1 byte = 2 ]
//	repeated, one record per document, documents ascending by DocID:
//	    DocIDDelta : uvarint   // first record = absolute DocID; rest = DocID - prevDocID
//	    FieldMask  : uvarint   // bit f set ⇒ the term occurs in indexed field f
//	    TF_f       : uvarint × popcount(FieldMask)  // per set bit, ascending field order
//	    PosDelta×ΣTF: uvarint  // GLOBAL (field-gapped) positions ascending; first
//	                           // absolute, rest delta. Σ TF_f of them.
//
// Documents are delta-encoded against the previous document in the chunk, so a
// chunk is self-describing. Positions are global (the indexer offsets each field
// by a fixed gap so a phrase cannot bridge fields) and delta-encoded within a
// document, so deltas are tiny. The per-field TF breakdown drives BM25F per-field
// weighting; positions stay global so the phrase merge is unchanged.
//
// A single-field index simply has FieldMask == 1 and one TF, so this format is
// uniform across one- and many-field indexes (no special case).
//
// A chunk holds at most ChunkSize documents, keeping the blob well under a page
// so it never spills to an overflow page on read-modify-write.

const (
	// PostingsVersion is the first byte of every fts:postings value. v2 added the
	// per-field TF breakdown (FieldMask + TF_f). The byte MUST be present so the
	// on-disk blob format can evolve in place. Old (v1) data is migrated by a full
	// re-index (the fts namespaces are cleared first), so this build only ever
	// decodes v2; a stray v1 byte is rejected with ErrUnknownVersion.
	PostingsVersion = 2

	// ChunkSize is the number of documents per postings chunk. It is part of the
	// on-disk key layout (key = Tuple(term, IntDocID/ChunkSize)); changing it
	// rekeys the whole index and forces a full re-index. Power of two, fixed.
	ChunkSize = 128

	// MaxFields is the number of indexed fields the FieldMask can represent.
	MaxFields = 64
)

// ErrCorruptChunk is returned when a postings blob cannot be decoded.
var ErrCorruptChunk = errors.New("fts: corrupt postings chunk")

// ErrUnknownVersion is returned when a postings blob carries a version this
// build does not understand (e.g. un-migrated v1 data).
var ErrUnknownVersion = errors.New("fts: unknown postings chunk version")

// Posting is one document's entry in a term's postings: the document's internal
// id, the set of indexed fields the term occurs in (Fields bitmask), the term
// frequency per occupied field (FieldTF, in ascending field order, one entry per
// set bit of Fields), and the ascending GLOBAL token positions. The total term
// frequency is len(Positions) == sum(FieldTF).
type Posting struct {
	DocID     uint64
	Fields    uint64
	FieldTF   []uint32
	Positions []uint32
}

// ChunkID returns the chunk a document id belongs to.
func ChunkID(docID uint64) uint64 { return docID / ChunkSize }

// AppendChunk encodes postings into a fresh chunk blob appended to dst (dst may
// be nil) and returns it. postings must be sorted ascending by DocID; each
// Posting's Positions must be sorted ascending; FieldTF must be in ascending
// field order with one entry per set bit of Fields and sum(FieldTF) ==
// len(Positions). The caller guarantees these.
func AppendChunk(dst []byte, postings []Posting) []byte {
	dst = append(dst, PostingsVersion)
	var prevDoc uint64
	for i := range postings {
		p := &postings[i]
		if i == 0 {
			dst = binary.AppendUvarint(dst, p.DocID)
		} else {
			dst = binary.AppendUvarint(dst, p.DocID-prevDoc)
		}
		prevDoc = p.DocID

		dst = binary.AppendUvarint(dst, p.Fields)
		for _, tf := range p.FieldTF {
			dst = binary.AppendUvarint(dst, uint64(tf))
		}

		var prevPos uint32
		for j, pos := range p.Positions {
			if j == 0 {
				dst = binary.AppendUvarint(dst, uint64(pos))
			} else {
				dst = binary.AppendUvarint(dst, uint64(pos-prevPos))
			}
			prevPos = pos
		}
	}
	return dst
}

// DecodeChunk decodes a whole chunk blob, appending its postings to dst (dst may
// be nil). It materializes positions; the read path should prefer ChunkReader to
// skip position decoding for documents it does not need.
func DecodeChunk(dst []Posting, blob []byte) ([]Posting, error) {
	dst, _, _, err := DecodeChunkInto(dst, nil, nil, blob)
	return dst, err
}

// DecodeChunkInto is DecodeChunk with caller-reused position and field-TF
// buffers: every posting's Positions and FieldTF slices reference posBuf / tfBuf,
// so a whole-chunk decode costs zero steady-state allocations. Both buffers are
// grown once up front to a safe upper bound (each encoded value is at least one
// byte), which guarantees the returned subslices are never invalidated by
