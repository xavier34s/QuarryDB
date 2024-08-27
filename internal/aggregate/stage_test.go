package aggregate

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// sliceSource mimics the real source stage: it yields transient rows from a
// reusable parser (the previous row's memory is invalidated by the next
// Parse, like the production DocBuffer parser) and resets RowArena once per
// row, acting as the default row owner.
type sliceSource struct {
	rows [][]byte
	idx  int
	p    anyenc.Parser
}

func newSliceSource(jsons ...string) *sliceSource {
	s := &sliceSource{}
	for _, j := range jsons {
		s.rows = append(s.rows, anyenc.MustParseJson(j).MarshalTo(nil))
	}
	return s
}

func (s *sliceSource) Next(ctx *Ctx) (*anyenc.Value, error) {
	ctx.RowArena.Reset()
	if s.idx >= len(s.rows) {
		return nil, nil
	}
	v, err := s.p.Parse(s.rows[s.idx])
	s.idx++
	return v, err
}

func (s *sliceSource) Close() {}

func (s *sliceSource) String() string { return "source" }

func newTestCtx() *Ctx {
	return &Ctx{
		Context:  context.Background(),
		RowArena: &anyenc.Arena{},
		Buf:      syncpool.NewSyncPool(1 << 20).GetDocBuf(),
		Mem:      NewMemAccount(DefaultMemoryLimit),
	}
}

// runPipeline builds and drains a pipeline, returning each emitted row
// re-encoded as a JSON string (copied out before the next pull).
func runPipeline(t *testing.T, src Stage, pipeline string, limits Limits) []string {
	t.Helper()
	specs, err := ParsePipeline(pipeline)
	require.NoError(t, err)
	root, err := Build(src, specs, limits, Env{})
	require.NoError(t, err)
	defer root.Close()
	ctx := newTestCtx()
	var res []string
	for {
		v, err := root.Next(ctx)
		require.NoError(t, err)
		if v == nil {
			break
		}
		res = append(res, v.String())
	}
	return res
}

func mustMarshalJson(j string) []byte {
	return anyenc.MustParseJson(j).MarshalTo(nil)
}

func jsonRows(t *testing.T, jsons ...string) []string {
	t.Helper()
	res := make([]string, len(jsons))
	for i, j := range jsons {
		res[i] = anyenc.MustParseJson(j).String()
	}
	return res
}

func TestMatchStage(t *testing.T) {
	src := newSliceSource(`{"id":1,"a":1}`, `{"id":2,"a":5}`, `{"id":3,"a":10}`)
	got := runPipeline(t, src, `[{"$match": {"a": {"$gte": 5}}}]`, Limits{})
	assert.Equal(t, jsonRows(t, `{"id":2,"a":5}`, `{"id":3,"a":10}`), got)
}

func TestMatchExprStage(t *testing.T) {
	t.Run("field-to-field compare", func(t *testing.T) {
		src := newSliceSource(
			`{"id":1,"allocated":5,"capacity":10}`,
			`{"id":2,"allocated":15,"capacity":10}`,
			`{"id":3,"allocated":10,"capacity":10}`,
		)
		got := runPipeline(t, src, `[{"$match": {"$expr": {"$gt": ["$allocated", "$capacity"]}}}]`, Limits{})
		assert.Equal(t, jsonRows(t, `{"id":2,"allocated":15,"capacity":10}`), got)
	})
	t.Run("truthiness", func(t *testing.T) {
		// $cond truthiness: false, 0, null, missing → drop; everything else —
		// including "", [] and {} — keeps the row.
		src := newSliceSource(
			`{"id":1,"f":false}`,
			`{"id":2,"f":0}`,
