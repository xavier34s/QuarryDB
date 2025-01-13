package anyenc

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestParserPool_GetPut pins the sync.Pool wrappers for Parser and proves the
// retrieved parser is functional (can Parse encoded bytes) — not just non-nil.
// Also verifies round-trip pointer identity: when a parser is Put back and a
// Get happens shortly after, under GOMAXPROCS(1) it is very likely (not
// guaranteed — sync.Pool drains during GC) that the exact same pointer is
// returned. We retry a bounded number of times before relaxing to a
// functional-only assertion.
func TestParserPool_GetPut(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))

	pp := &ParserPool{}
	p := pp.Get()
	require.NotNil(t, p, "empty pool returns a fresh Parser")

	// Prove the fresh parser actually works.
	encoded := MustParseJson(`"hello"`).MarshalTo(nil)
	v, err := p.Parse(encoded)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(v.GetStringBytes()))

	// Seed p with observable state before Put so any returned pointer that
	// equals p definitionally came from the pool.
	_, err = p.Parse(encoded)
	require.NoError(t, err)
	pp.Put(p)

	// After Put, Get must return a usable Parser. sync.Pool is
	// non-deterministic, but either branch (pooled or fresh fallback) must
	// produce a working Parser.  Try up to 10 times to see the same pointer;
	// if the pool GC'd the entry, that's acceptable — still require the
	// returned parser works on the encoded bytes.
	var p2 *Parser
	var sameIdentity bool
	for i := 0; i < 10; i++ {
		p2 = pp.Get()
		if p2 == p {
			sameIdentity = true
			break
		}
		pp.Put(p2)
	}
	require.NotNil(t, p2)
	if !sameIdentity {
		t.Log("pool GC'd the pointer before any Get retrieved it (acceptable)")
	}
