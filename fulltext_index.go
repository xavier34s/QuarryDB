package quarrydb

import (
	"context"
	"encoding/binary"
	"errors"
	"slices"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/fts"
)

// fulltext_index.go implements the write side of the full-text index: the five
// B-tree namespaces and the per-document maintenance run inside the write tx.
// See docs/fts/DESIGN.md for the format and rationale. The pure algorithms
// (analysis, postings codec) live in internal/fts.

// ftsPosGap is the position gap inserted between two indexed fields so a phrase
// query cannot match across a field boundary (title end → body start).
const ftsPosGap = 100

// fts namespace parts (per index): ftx:<coll>:<index>:<part>
const (
	ftsPartMap     = "map"  // StringDocID ⇄ IntDocID
	ftsPartMeta    = "meta" // global counters (seq, N, tokens)
	ftsPartVocab   = "vocab"
	ftsPartDocinfo = "info" // IntDocID → doc length (tokens)
	ftsPartPost    = "post" // Tuple(term, chunkID) → postings chunk
)

func ftsNsName(collName, indexName, part string) string {
	return "ftx:" + collName + ":" + indexName + ":" + part
}

// docmap key prefixes (the forward and reverse maps share one namespace).
const (
	ftsMapForward = 'f' // 'f' + stringID  → uvarint(IntDocID)
	ftsMapReverse = 'r' // 'r' + IntDocID8 → stringID
)

// meta keys.
var (
	ftsMetaSeq    = []byte("seq") // last allocated IntDocID
	ftsMetaCount  = []byte("N")   // number of indexed documents
	ftsMetaTokens = []byte("tok") // total tokens across all documents
	ftsMetaFormat = []byte("fmt") // on-disk postings format version (see fts.PostingsVersion)
)

// ftsIndex is a live full-text index bound to its five namespaces.
type ftsIndex struct {
	c    *collection
	info IndexInfo

	fieldPaths [][]string

	nsMap     *btree.Namespace
	nsMeta    *btree.Namespace
	nsVocab   *btree.Namespace
	nsDocinfo *btree.Namespace
	nsPost    *btree.Namespace

	// nsNames holds the five namespace names in bindNamespaces order, and
	// catalogKey the index's system-namespace key — the identity of the
	// generation this handle was built from, captured at construction/bind and
	// immutable (see index.nsName).
	nsNames    [5]string
	catalogKey []byte

	az *fts.Analyzer

	// pending is the per-tx write-back buffer (postings + vocab deltas), flushed
	// at commit. See fulltext_pending.go.
	pending ftsPending

	// leadingTokenless is set by appendFieldTokens (reset by analyzeInto)
	// when the document's first token comes from an array element preceded,
	// in the same array, by elements that yielded none: the one shape whose
	// positions builds up to v2.3.0 laid out differently (shifted by a gap per
	// such element). updateDoc rewrites a flagged document whole instead of
	// diffing, so stored positions from either layout never mix with new
	// ones. legacyLeadingGap reproduces the old layout for tests.
	leadingTokenless bool
	legacyLeadingGap bool

	// nFields is the number of indexed fields (== len(fieldPaths)); each token's
	// field index keys into the FieldMask / per-field TF of the v2 postings.
	nFields int

	// scratch buffers, writer-owned (single writer, serialized by btree writeMu)
	keyBuf   []byte
	valBuf   []byte
	tokBuf   []fts.Token         // analyze() output (also old-doc tokens in updateDoc)
	tokBufB  []fts.Token         // new-doc tokens in updateDoc
	termBufA map[string][]uint32 // reused term->positions for insert/delete + old-doc
	termBufB map[string][]uint32 // reused term->positions for new-doc in updateDoc
	chunkPL  []fts.Posting
	mergeBuf []fts.Posting // flushChunk merge scratch

	// fieldStarts[f] is the global position at which indexed field f begins (after
	// the per-field gap); fieldStarts[nFields] is the end. analyzeInto fills it so
	// fieldBreakdown can attribute each term position to its field. fieldTFBuf is
	// the reused dense per-field TF scratch.
	fieldStarts []uint32
	// fieldStartsOld snapshots the OLD document's fieldStarts in updateDoc (analyzeInto
	// overwrites fieldStarts with the new doc's). When old and new starts differ, the
	// field ranges moved, so identical positions no longer imply identical field
	// attribution and the unchanged-positions skip must be disabled.
	fieldStartsOld []uint32
	fieldTFBuf     []uint32

	// flushChunk scratch: decoded-positions arena, decoded per-field-TF arena,
	// existing-chunk value buffer, sorted added-id buffer — reused across chunks.
	posDecode   []uint32
	tfDecode    []uint32
	chunkValBuf []byte
	addIDsBuf   []uint64

	// posFree recycles per-term position slices harvested by termPostingsInto
	// when it clears its map (clear() would otherwise drop their capacity and
	// force one allocation per distinct term per document).
	posFree [][]uint32
}

// newFtsIndex makes the handle of a full-text index of the collection, under
// the name collName that the view it is read from has for it (see
// catalogKey).
func newFtsIndex(c *collection, collName string, info IndexInfo) (*ftsIndex, error) {
	fx := &ftsIndex{c: c, info: info, az: fts.NewAnalyzer(),
		catalogKey: indexKey(collName, info.Name)}
	for _, field := range info.Fields {
		fields, _ := parseIndexField(field)
		if slices.Contains(fields, "") {
			return nil, errors.New("fts: invalid index field: '" + field + "'")
		}
		fx.fieldPaths = append(fx.fieldPaths, fields)
	}
	if len(fx.fieldPaths) == 0 {
		return nil, errors.New("fts: index requires at least one field")
	}
	if len(fx.fieldPaths) > fts.MaxFields {
		return nil, errors.New("fts: too many full-text fields (max 64)")
	}
	fx.nFields = len(fx.fieldPaths)
	if p := info.Fulltext; p != nil {
		if p.B < 0 || p.B > 1 {
			return nil, errors.New("fts: Fulltext.B must be in [0,1]")
		}
		if p.K1 < 0 {
			return nil, errors.New("fts: Fulltext.K1 must be >= 0")
		}
		for field, w := range p.Weights {
			if !slices.Contains(info.Fields, field) {
				return nil, errors.New("fts: Fulltext.Weights references unknown field: " + field)
			}
			if w < 0 {
				return nil, errors.New("fts: Fulltext.Weights must be >= 0 for field: " + field)
			}
		}
	}
	return fx, nil
}

