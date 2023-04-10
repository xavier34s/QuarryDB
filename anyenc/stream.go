package anyenc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
)

// A stream is a sequence of encoded values written back to back with nothing
// between them, so one MarshalTo output, or several concatenated, is a valid
// stream. Values delimit themselves, except that a top-level string needs the
// byte after its terminator to tell an escape pair from the end of the value
// (see escape.go), which a Reader gets from the next value or from EOF.

const (
	// streamBufSize is the Writer flush threshold and the Reader's minimum
	// buffer growth.
	streamBufSize = 64 << 10
	// streamBufKeep is the buffer size a Writer or Reader keeps without question.
	// Above it, a buffer grown by one huge value is given back once the stream
	// has moved on, so the value does not pin it for the rest of a long export.
	// The bound is generous because re-growing costs a copy per doubling:
	// ordinary large values never reach it, only outliers do.
	streamBufKeep = 4 << 20
	// streamShrinkAfter is how many consecutive small values it takes to call a
	// large value past. A large value resets the count, so a stream that keeps
	// producing them never gives its buffer back and never re-grows it.
	streamShrinkAfter = 64
	// maxStreamValueSize bounds one value: what a Reader buffers for it and
	// what a Writer emits for it, so corrupt input (a lost terminator, a bogus
	// length header) fails instead of pulling the rest of the stream into
	// memory, and no Writer builds a dump its Reader would reject. Same bound
	// the parser puts on a decompressed object.
	maxStreamValueSize = maxDecompressedSize
	// maxEmptyReads is how many consecutive (0, nil) reads Reader tolerates
	// before failing with io.ErrNoProgress.
	maxEmptyReads = 100
)

var (
	// ErrValueTooLarge reports a value over the stream limit: written, or
	// declared by a length header in the input.
	ErrValueTooLarge = errors.New("anyenc: value exceeds stream limit")
	// ErrUnknownValueType reports a value MarshalTo cannot encode, which would
	// leave nothing in the stream in its place.
	ErrUnknownValueType = errors.New("anyenc: value of unknown type")
)

// Writer writes a stream of encoded values to an io.Writer.
//
// Values are buffered: call Flush after the last Write. After an error, every
// call returns that error.
type Writer struct {
	w        io.Writer
	buf      []byte
	err      error
	limit    int // max bytes for one value
	sinceBig int // consecutive small values written
}

// NewWriter returns a Writer that writes to w.
func NewWriter(w io.Writer) *Writer {
	return &Writer{w: w, buf: make([]byte, 0, streamBufSize), limit: maxStreamValueSize}
}

// Write appends the encoding of v to the stream. Values a Reader could not
// read back are rejected and left out of the stream, without ending it: one
// over the size limit, and one of an unknown type, which MarshalTo encodes as
// nothing at all. Only v itself is checked for that - a value of unknown type
// nested inside v encodes as nothing wherever it sits, stream or document.
func (w *Writer) Write(v *Value) error {
	if w.err != nil {
		return w.err
	}
	// The size is measured after marshaling, which for an oversized value
	// allocates it first. Pre-checking with IsSizeBigger costs 40% of Write on
	// every ordinary value to bound a case the caller already holds in memory:
	// here the limit keeps dumps readable, it does not fend off hostile input
	// the way the Reader's does.
	mark := len(w.buf)
	w.buf = v.MarshalTo(w.buf)
	n := len(w.buf) - mark
	switch {
	case n == 0:
		w.buf = w.buf[:mark]
		return fmt.Errorf("%w: type %d", ErrUnknownValueType, v.Type())
	case n > w.limit:
		w.buf = w.buf[:mark]
		return fmt.Errorf("%w: %d bytes, limit %d", ErrValueTooLarge, n, w.limit)
	}
	if n > streamBufSize {
		w.sinceBig = 0
	} else {
		w.sinceBig++
	}
	if len(w.buf) >= streamBufSize {
		return w.Flush()
	}
