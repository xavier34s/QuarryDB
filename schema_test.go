package quarrydb

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// countSchemaLoads counts the loads of a schema from the catalog until the
// test ends.
func countSchemaLoads(t *testing.T) *int {
	n := new(int)
	testHookLoadSchema = func() { *n++ }
	t.Cleanup(func() { testHookLoadSchema = nil })
	return n
}

func hasIndex(c Collection, name string) bool {
	for _, idx := range c.GetIndexes() {
		if idx.Info().Name == name {
			return true
		}
	}
	return false
}

// The window between loading a handle and registering it: a schema change
// committed through an earlier handle, closed since, lands in it. The loaded
// version predates the change and must not become the head.
func TestOpenCollection_SchemaChangeBetweenLoadAndRegistration(t *testing.T) {
	fx := newFixture(t)
	a, err := fx.CreateCollection(ctx, "a")
	require.NoError(t, err)
	require.NoError(t, a.Close())

	hooked := false
	testHookBeforeRegister = func(name string) {
		if name != "a" || hooked {
			return
		}
		hooked = true
		h0, err := fx.OpenCollection(ctx, "a")
		require.NoError(t, err)
		require.NoError(t, h0.EnsureIndex(ctx, IndexInfo{Name: "k", Fields: []string{"k"}}))
		require.NoError(t, h0.Close())
	}
	t.Cleanup(func() { testHookBeforeRegister = nil })

	h, err := fx.OpenCollection(ctx, "a")
	require.NoError(t, err)
	require.True(t, hooked)
	require.NoError(t, h.Insert(ctx, anyenc.MustParseJson(`{"id":1,"k":5}`)))
	assert.True(t, hasIndex(h, "k"))
	n, err := h.Find(`{"k":5}`).IndexHint(IndexHint{IndexName: "k", Boost: 1_000_000}).Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "the document was committed without its index entry")
	require.NoError(t, fx.IntegrityCheck(ctx))
}

// A schema commit of this process costs the handles it did not go through
// nothing: no catalog read on their next use, however many there are.
func TestResolve_LocalSchemaCommitLeavesOtherHandlesAlone(t *testing.T) {
	fx := newFixture(t)
	colls := make([]Collection, 50)
	for i := range colls {
		var err error
		colls[i], err = fx.CreateCollection(ctx, fmt.Sprintf("c%02d", i))
		require.NoError(t, err)
		require.NoError(t, colls[i].EnsureIndex(ctx, IndexInfo{Fields: []string{"a"}}))
		require.NoError(t, colls[i].Insert(ctx, anyenc.MustParseJson(`{"id":1,"a":1}`)))
	}
	loads := countSchemaLoads(t)

	extra, err := fx.CreateCollection(ctx, "extra")
	require.NoError(t, err)
	require.NoError(t, colls[0].EnsureIndex(ctx, IndexInfo{Fields: []string{"b"}}))
	require.NoError(t, extra.Drop(ctx))
	*loads = 0

	for _, c := range colls {
		_, err := c.FindId(ctx, 1)
		require.NoError(t, err)
		n, err := c.Find(`{"a":1}`).Count(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, n)
		require.NoError(t, c.Insert(ctx, anyenc.MustParseJson(`{"id":2,"a":2}`)))
	}
	assert.Zero(t, *loads)
}

// Another process's schema change is checked per handle, by the first
// transaction that uses it: once for the handle used, never for the others.
func TestResolve_PeerSchemaChangeVerifiesOnFirstUse(t *testing.T) {
	skipIfInMemory(t, "staleness counters model cross-process commits; not applicable in-memory")
	fx := newFixture(t)
	dbi := fx.DB.(*db)
	colls := make([]Collection, 50)
	for i := range colls {
		var err error
		colls[i], err = fx.CreateCollection(ctx, fmt.Sprintf("c%02d", i))
		require.NoError(t, err)
		require.NoError(t, colls[i].Insert(ctx, anyenc.MustParseJson(`{"id":1,"a":1}`)))
	}
	loads := countSchemaLoads(t)

	peerSchemaChangeNow(t, dbi)
	for range 3 {
		n, err := colls[7].Count(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, n)
		_, err = colls[7].FindId(ctx, 1)
		require.NoError(t, err)
	}
	assert.Equal(t, 1, *loads, "one check of the one handle used")

	// The same through the fast point lookup alone, and through a write.
	peerSchemaChangeNow(t, dbi)
	*loads = 0
	for range 3 {
		_, err := colls[8].FindId(ctx, 1)
		require.NoError(t, err)
	}
	assert.Equal(t, 1, *loads)
	peerSchemaChangeNow(t, dbi)
	*loads = 0
	require.NoError(t, colls[9].Insert(ctx, anyenc.MustParseJson(`{"id":2,"a":2}`)))
	require.NoError(t, colls[9].Insert(ctx, anyenc.MustParseJson(`{"id":3,"a":3}`)))
	assert.Equal(t, 1, *loads)
}

// A reader that begins between a commit becoming visible and the epoch
// catching up with it — instructions apart, inside the btree commit — waits
// for the epoch: the heads and the registry of that moment are the
// pre-commit ones. It then works with the committed head, replaces nothing
// and takes the commit for no other process's. When the announcement is
// withdrawn instead — the commit of this process published nothing, the
// cookie is another process's — the reader starts a generation and works
// through its own view.
func TestResolve_ReaderBetweenCommitAndEpoch(t *testing.T) {
	setup := func(t *testing.T) (*fixture, *db, Collection, *schemaEpoch, *schemaEpoch) {
		fx := newFixture(t)
		coll, err := fx.CreateCollection(ctx, "c")
		require.NoError(t, err)
		require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{Name: "a", Fields: []string{"a"}}))
		for i := range 10 {
			require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(fmt.Sprintf(`{"id":%d,"a":%d}`, i, i))))
		}
		dbi := fx.DB.(*db)
		// The commit, and the epoch put back where that reader finds it:
		// the cookie announced, known one behind.
		before := dbi.epoch.Load()
		require.NoError(t, coll.DropIndex(ctx, "a"))
		after := dbi.epoch.Load()
		require.Equal(t, before.known+1, after.known)
		dbi.epoch.Store(before)
		dbi.announceCookie(after.known)
		return fx, dbi, coll, before, after
	}
	noDroppedIndex := func(t *testing.T, coll Collection) {
		n, err := coll.Find(`{"a":{"$gte":5}}`).IndexHint(IndexHint{IndexName: "a", Boost: 1_000_000}).Count(ctx)
		require.NoError(t, err)
		assert.Equal(t, 5, n)
		exp, err := coll.Find(`{"a":{"$gte":5}}`).Explain(ctx)
		require.NoError(t, err)
		for _, ie := range exp.Indexes {
			assert.NotEqual(t, "a", ie.Name, "the dropped index is a candidate for a reader past the commit")
		}
		_, err = coll.FindId(ctx, 1)
		require.NoError(t, err)
	}

	t.Run("epoch catches up", func(t *testing.T) {
		_, dbi, coll, before, after := setup(t)
		c := coll.(*collection)
		head := c.cur()
		loads := countSchemaLoads(t)
		// The commit hook, as the btree commit runs it, while the reader
		// waits for it.
		done := make(chan struct{})
		go func() {
			defer close(done)
			time.Sleep(2 * time.Millisecond)
			dbi.schemaCommitted(0, after.known)
		}()
		noDroppedIndex(t, coll)
		<-done
		assert.Zero(t, *loads, "the reader did not wait for the epoch")
		assert.True(t, head == c.cur())
		assert.Equal(t, before.gen, dbi.epoch.Load().gen, "an own commit was taken for another process's")
		assert.Equal(t, after.known, dbi.epoch.Load().known)
	})

	t.Run("announcement withdrawn", func(t *testing.T) {
		_, dbi, coll, before, after := setup(t)
		c := coll.(*collection)
		head := c.cur()
		loads := countSchemaLoads(t)
		done := make(chan struct{})
		go func() {
			defer close(done)
			time.Sleep(2 * time.Millisecond)
			dbi.endAnnouncement(after.known)
		}()
		noDroppedIndex(t, coll)
		<-done
		assert.NotZero(t, *loads, "the reader trusted a head of a generation it is not in")
		assert.Equal(t, before.gen+1, dbi.epoch.Load().gen, "the cookie is another process's")
		assert.Equal(t, after.known, dbi.epoch.Load().known)
		assert.True(t, head == c.cur(), "the first reader of the generation confirmed the committed head")
		assert.Equal(t, before.gen+1, c.cur().gen.Load())
	})
}

// A version is not trusted between two cookies at which it merely checks out
// the same. Another process drops an index and recreates it, and the new
// tree lands on the freed root page: the head looks identical before and
// after. A reader whose snapshot lies between the two commits has no such
// index.
func TestResolve_NoRangeFromTwoChecks(t *testing.T) {
	skipIfInMemory(t, "staleness counters model cross-process commits; not applicable in-memory")
	fx := newFixture(t)
	dbi := fx.DB.(*db)
	coll, err := fx.CreateCollection(ctx, "c")
	require.NoError(t, err)
	info := IndexInfo{Name: "k", Fields: []string{"k"}}
	require.NoError(t, coll.EnsureIndex(ctx, info))
	for i := range 20 {
		require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(fmt.Sprintf(`{"id":%d,"k":%d}`, i, i))))
