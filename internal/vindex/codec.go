package vindex

import (
	"encoding/binary"
	"errors"
	"math"
	"math/rand/v2"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/vecf"
)

// On-disk record formats for the four namespaces. Integers are little-endian.
// Vectors are stored/read as the host float32 layout (amd64 and arm64 are both
// little-endian); a cross-endian build would need an explicit swap.

const metaVersion = 1

// meta is the single vmeta record (key metaKey).
type meta struct {
	dim          int
	m            int
	m0           int
	efC          int
	efS          int
	ml           float64
	entryLabel   uint32
	topLayer     int32
	count        int64
	deletedCount int64
	nextLabel    uint32
	metric       Metric
	hasEntry     bool
	quant        Quantization
	// l0Gen is a monotonic version bumped on every write that changes layer 0
	// (insert/replace/delete). Hybrid-mode searches use it to detect when the
	// RAM layer-0 mirror is stale relative to the read snapshot (in this process
	// or a peer) and must be rebuilt. Persisted at the meta tail (back-compat:
	// absent in older records => 0).
	l0Gen uint64
	// build identifies the build of the index: a random value taken when the
	// index is built or rebuilt (compaction), never by a write. An open
	// object serves a view only for the build the view's meta names (BuildOf):
	// a rebuild can land every namespace back on its old root pages, and the
	// object's RAM state belongs to its own build. Persisted at the meta tail
	// (back-compat: absent in older records => 0, equal to any other 0).
	build uint64
}

var metaKey = []byte("m")

func encodeMeta(buf []byte, mt *meta) []byte {
	var b [4]byte
	put32 := func(v uint32) { binary.LittleEndian.PutUint32(b[:], v); buf = append(buf, b[:]...) }
	put64 := func(v uint64) {
		var x [8]byte
		binary.LittleEndian.PutUint64(x[:], v)
		buf = append(buf, x[:]...)
	}
	put32(metaVersion)
	put32(uint32(mt.dim))
	buf = append(buf, byte(mt.metric))
	put32(uint32(mt.m))
	put32(uint32(mt.m0))
	put32(uint32(mt.efC))
	put32(uint32(mt.efS))
	put64(math.Float64bits(mt.ml))
	put32(mt.entryLabel)
	put32(uint32(mt.topLayer))
	put64(uint64(mt.count))
	put32(mt.nextLabel)
	put64(uint64(mt.deletedCount))
	if mt.hasEntry {
		buf = append(buf, 1)
	} else {
		buf = append(buf, 0)
	}
	buf = append(buf, byte(mt.quant))
	put64(mt.l0Gen)
	put64(mt.build)
	return buf
}

func decodeMeta(data []byte) (*meta, error) {
	if len(data) < 4 {
		return nil, errors.New("vindex: meta too short")
	}
	off := 0
	get32 := func() uint32 { v := binary.LittleEndian.Uint32(data[off:]); off += 4; return v }
	get64 := func() uint64 { v := binary.LittleEndian.Uint64(data[off:]); off += 8; return v }
	if v := get32(); v != metaVersion {
		return nil, errors.New("vindex: unsupported meta version")
	}
	mt := &meta{}
