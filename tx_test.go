package quarrydb

import (
	"errors"
	"fmt"
	"math/rand"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/qplanner"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// blockingFilter keeps the call evaluating it in progress: Ok blocks until
// release is closed. entered is closed as Ok first runs: the collection
// must hold a document for Ok to be reached.
type blockingFilter struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newBlockingFilter() *blockingFilter {
	return &blockingFilter{entered: make(chan struct{}), release: make(chan struct{})}
}

func (f *blockingFilter) Ok(*anyenc.Value, *syncpool.DocBuffer) bool {
	f.once.Do(func() { close(f.entered) })
	<-f.release
	return true
}

func (f *blockingFilter) IndexBounds(_ string, bs query.Bounds) query.Bounds { return bs }

func (f *blockingFilter) String() string { return "blocking" }

// blockingModifier parks the modifier it runs until released, like
// blockingFilter.
type blockingModifier struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newBlockingModifier() *blockingModifier {
	return &blockingModifier{entered: make(chan struct{}), release: make(chan struct{})}
}

func (m *blockingModifier) Modify(a *anyenc.Arena, v *anyenc.Value) (*anyenc.Value, bool, error) {
	m.once.Do(func() { close(m.entered) })
	<-m.release
	v.Set("m", a.NewNumberInt(1))
	return v, true, nil
}

func TestDb_WriteTx(t *testing.T) {
	t.Run("err other instance", func(t *testing.T) {
		fx := newFixture(t)
		fx2 := newFixture(t)

		tx, err := fx2.WriteTx(ctx)
		require.NoError(t, err)
		defer tx.Rollback()

		_, err = fx.CreateCollection(tx.Context(), "test")
		assert.ErrorIs(t, err, ErrTxOtherInstance)
	})
	t.Run("err tx been used", func(t *testing.T) {
		fx := newFixture(t)

		tx, err := fx.WriteTx(ctx)
		require.NoError(t, err)
		require.NoError(t, tx.Commit())

		_, err = fx.CreateCollection(tx.Context(), "test")
		assert.ErrorIs(t, err, ErrTxIsUsed)
	})
	t.Run("rollback + savepoint rollback", func(t *testing.T) {
		fx := newFixture(t)
		coll, err := fx.CreateCollection(ctx, "test")
		require.NoError(t, err)

		tx, err := fx.WriteTx(ctx)
		require.NoError(t, err)

		require.NoError(t, coll.Insert(tx.Context(),
			anyenc.MustParseJson(`{"id":1,"a":1}`),
			anyenc.MustParseJson(`{"id":2,"a":2}`),
			anyenc.MustParseJson(`{"id":3,"a":3}`),
		))
		assertCollCountInTx(tx.Context(), t, coll, 3)

		// this insert will fail because id:1 already exists, and should rollback to savepoint
		require.Error(t, coll.Insert(tx.Context(),
			anyenc.MustParseJson(`{"id":4,"a":4}`),
			anyenc.MustParseJson(`{"id":5,"a":5}`),
			anyenc.MustParseJson(`{"id":1,"a":6}`),
		))
		assertCollCountInTx(tx.Context(), t, coll, 3)

		require.NoError(t, tx.Rollback())
		assertCollCount(t, coll, 0)
	})
	// A savepoint ends with its transaction: finishing it afterwards fails
	// and leaves the state of the next writer alone.
	t.Run("savepoint outlives its tx", func(t *testing.T) {
		fx := newFixture(t)
		coll, err := fx.CreateCollection(ctx, "test")
		require.NoError(t, err)
		require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{Kind: IndexKindFulltext, Fields: []string{"body"}}))

		for i, finish := range []func(WriteTx) error{WriteTx.Commit, WriteTx.Rollback} {
			tx, err := fx.WriteTx(ctx)
			require.NoError(t, err)
			sp, err := fx.WriteTx(tx.Context())
			require.NoError(t, err)
			assert.False(t, sp.Done())
			require.NoError(t, tx.Commit())
			assert.True(t, sp.Done())

			// The next writer has postings buffered when the stale handle is used.
			next, err := fx.WriteTx(ctx)
			require.NoError(t, err)
			require.NoError(t, coll.Insert(next.Context(), anyenc.MustParseJson(fmt.Sprintf(`{"id":%d,"body":"word%d"}`, i, i))))
			assert.ErrorIs(t, finish(sp), ErrTxIsUsed)
			require.NoError(t, next.Commit())

			n, err := coll.Find(fmt.Sprintf(`{"$text":{"$search":"word%d"}}`, i)).Count(ctx)
			require.NoError(t, err)
			assert.Equal(t, 1, n)
		}
	})
	// A savepoint ends with the savepoint that encloses it: finishing it
	// afterwards fails and undoes nothing the transaction has done since.
	t.Run("savepoint outlives its enclosing savepoint", func(t *testing.T) {
		ends := map[string]func(WriteTx) error{"commit": WriteTx.Commit, "rollback": WriteTx.Rollback}
		for outerName, endOuter := range ends {
			for innerName, endInner := range ends {
				t.Run(outerName+" then "+innerName, func(t *testing.T) {
					fx := newFixture(t)
					dropped, err := fx.CreateCollection(ctx, "dropped")
					require.NoError(t, err)

					tx, err := fx.WriteTx(ctx)
					require.NoError(t, err)
					outer, err := fx.WriteTx(tx.Context())
					require.NoError(t, err)
					// A schema change leaves the undo log and the publication
					// list at different lengths for the inner savepoint to mark.
					_, err = fx.CreateCollection(tx.Context(), "inOuter")
					require.NoError(t, err)
					inner, err := fx.WriteTx(tx.Context())
					require.NoError(t, err)
					assert.False(t, inner.Done())
					require.NoError(t, endOuter(outer))
					assert.True(t, inner.Done())

					// A savepoint opened now takes the btree savepoint id the
					// inner one had.
					fresh, err := fx.WriteTx(tx.Context())
					require.NoError(t, err)
					created, err := fx.CreateCollection(tx.Context(), "created")
					require.NoError(t, err)
					require.NoError(t, created.Insert(tx.Context(), anyenc.MustParseJson(`{"id":1}`)))
					require.NoError(t, dropped.Drop(tx.Context()))

					assert.ErrorIs(t, endInner(inner), ErrTxIsUsed)
					assert.False(t, fresh.Done())
					require.NoError(t, fresh.Commit())
					require.NoError(t, tx.Commit())

					assertCollCount(t, created, 1)
					_, err = dropped.Count(ctx)
					assert.ErrorIs(t, err, ErrCollectionClosed)
					_, err = fx.OpenCollection(ctx, "dropped")
					assert.ErrorIs(t, err, ErrCollectionNotFound)
					_, err = fx.OpenCollection(ctx, "inOuter")
					if outerName == "commit" {
						require.NoError(t, err)
					} else {
						assert.ErrorIs(t, err, ErrCollectionNotFound)
					}
					require.NoError(t, fx.IntegrityCheck(ctx))
				})
			}
		}
	})
	t.Run("rollback - commit race", func(t *testing.T) {
		fx := newFixture(t)
		coll, err := fx.CreateCollection(ctx, "test")
		require.NoError(t, err)
		var wg sync.WaitGroup

		var insertFunc = func() {
			tx, txErr := coll.WriteTx(ctx)
			require.NoError(t, txErr)
			defer func() {
				assert.NoError(t, tx.Rollback())
			}()
			assert.NoError(t, coll.Insert(tx.Context(), anyenc.MustParseJson(fmt.Sprintf(`{"id":"%s", "data": %d}`, anyenc.NewObjectID().Hex(), rand.Int()))))
			assert.NoError(t, tx.Commit())
		}

		for range 10 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 100 {
					insertFunc()
				}
			}()
		}
		wg.Wait()
	})
}

// A call on a transaction while another call on it is in progress — from
// a second goroutine — panics with ErrTxConcurrentCalls (txHandle.enter),
// and the transaction stays usable by the call that was in progress.
func TestTx_ConcurrentCalls(t *testing.T) {
	// during runs body while a count with a blocking filter is in progress
	// on tx from another goroutine, and lets that count finish after.
	during := func(t *testing.T, coll Collection, tx ReadTx, body func()) {
		t.Helper()
		f := newBlockingFilter()
		held := make(chan error, 1)
		go func() {
			_, err := coll.Find(f).Count(tx.Context())
			held <- err
		}()
		<-f.entered
		body()
		close(f.release)
		require.NoError(t, <-held)
	}

	t.Run("write tx", func(t *testing.T) {
		fx := newFixture(t)
		coll, err := fx.CreateCollection(ctx, "test")
		require.NoError(t, err)
		require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(`{"id":1,"a":1}`)))
		tx, err := fx.WriteTx(ctx)
		require.NoError(t, err)
		// Sorted in memory: Doc reads the document through the cursor (a
		// call).
		iter, err := coll.Find(nil).Sort("-a").Iter(tx.Context())
		require.NoError(t, err)
		require.True(t, iter.Next())
		during(t, coll, tx, func() {
			require.PanicsWithValue(t, ErrTxConcurrentCalls, func() { _, _ = coll.Count(tx.Context()) })
			require.PanicsWithValue(t, ErrTxConcurrentCalls, func() { _ = coll.Insert(tx.Context(), anyenc.MustParseJson(`{"id":2}`)) })
			require.PanicsWithValue(t, ErrTxConcurrentCalls, func() { _, _ = fx.WriteTx(tx.Context()) })
			require.PanicsWithValue(t, ErrTxConcurrentCalls, func() { _, _ = fx.OpenCollection(tx.Context(), "test") })
			require.PanicsWithValue(t, ErrTxConcurrentCalls, func() { _, _ = fx.Collection(tx.Context(), "test") })
			require.PanicsWithValue(t, ErrTxConcurrentCalls, func() { _, _ = coll.Aggregate(`[{"$count":"n"}]`).Count(tx.Context()) })
			require.PanicsWithValue(t, ErrTxConcurrentCalls, func() { _, _ = iter.Doc() })
			require.PanicsWithValue(t, ErrTxConcurrentCalls, func() { iter.Next() })
			require.PanicsWithValue(t, ErrTxConcurrentCalls, func() { _ = iter.Close() })
			require.PanicsWithValue(t, ErrTxConcurrentCalls, func() { tx.SetModified() })
		})
		// The call that was in progress has ended: the transaction goes on,
		// and the refused calls changed nothing — the iterator is open.
		_, err = iter.Doc()
		require.NoError(t, err)
		require.False(t, iter.Next())
		require.NoError(t, iter.Close())
		require.NoError(t, coll.Insert(tx.Context(), anyenc.MustParseJson(`{"id":2}`)))
		require.NoError(t, tx.Commit())
		assertCollCount(t, coll, 2)
	})

	t.Run("read tx", func(t *testing.T) {
		fx := newFixture(t)
		coll, err := fx.CreateCollection(ctx, "test")
		require.NoError(t, err)
		require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(`{"id":1}`)))
		tx, err := fx.ReadTx(ctx)
		require.NoError(t, err)
		during(t, coll, tx, func() {
			require.PanicsWithValue(t, ErrTxConcurrentCalls, func() { _, _ = coll.FindId(tx.Context(), 1) })
		})
		_, err = coll.FindId(tx.Context(), 1)
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
	})

	t.Run("savepoint", func(t *testing.T) {
		fx := newFixture(t)
		coll, err := fx.CreateCollection(ctx, "test")
		require.NoError(t, err)
		require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(`{"id":0}`)))
		tx, err := fx.WriteTx(ctx)
		require.NoError(t, err)
		sp, err := fx.WriteTx(tx.Context())
		require.NoError(t, err)
		// A savepoint's methods, and the calls made through its context,
		// are calls on the transaction.
		during(t, coll, tx, func() {
			require.PanicsWithValue(t, ErrTxConcurrentCalls, func() { _ = coll.Insert(sp.Context(), anyenc.MustParseJson(`{"id":1}`)) })
			require.PanicsWithValue(t, ErrTxConcurrentCalls, func() { sp.SetModified() })
		})
		require.NoError(t, coll.Insert(sp.Context(), anyenc.MustParseJson(`{"id":1}`)))
		require.NoError(t, sp.Commit())
		require.NoError(t, tx.Commit())
		assertCollCount(t, coll, 2)
	})

	// Several goroutines counting on one write transaction: a call the
	// check refuses never reaches the btree page cache the transaction
	// owns, built for one caller, so with -race this subtest reports
	// nothing. Each goroutine retries a refused call, and the transaction
	// commits. The refusals are not asserted: the overlap is near certain,
	// not guaranteed.
	t.Run("counts from several goroutines", func(t *testing.T) {
		fx := newFixture(t)
		coll, err := fx.CreateCollection(ctx, "test")
		require.NoError(t, err)
		require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{Fields: []string{"a"}}))
		for i := 0; i < 2000; i++ {
			require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(fmt.Sprintf(`{"id":%d,"a":%d}`, i, i%100))))
		}
		tx, err := fx.WriteTx(ctx)
		require.NoError(t, err)
		count := func() (n int, err error) {
			defer func() {
				if r := recover(); r != nil {
					if r != ErrTxConcurrentCalls {
						panic(r)
					}
					err = ErrTxConcurrentCalls
				}
			}()
			return coll.Find(`{"a":{"$gt":5}}`).Count(tx.Context())
		}
		var refused atomic.Int32
		var wg sync.WaitGroup
		errs := make(chan error, 4)
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 20; j++ {
					n, err := count()
					if errors.Is(err, ErrTxConcurrentCalls) {
						refused.Add(1)
						runtime.Gosched()
						j--
						continue
					}
					if err != nil {
						errs <- err
						return
					}
					if n != 2000-6*20 {
						errs <- fmt.Errorf("count %d", n)
						return
					}
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
		t.Logf("refused calls: %d", refused.Load())
		require.NoError(t, tx.Commit())
	})

	// Commit and Rollback wait a call in progress out: a deferred Rollback
	// ends the transaction after a refused call, and the writer lock goes
	// with it.
	t.Run("an end waits for the call in progress", func(t *testing.T) {
		for name, end := range map[string]func(WriteTx) error{"rollback": WriteTx.Rollback, "commit": WriteTx.Commit} {
			t.Run(name, func(t *testing.T) {
				fx := newFixture(t)
				coll, err := fx.CreateCollection(ctx, "test")
				require.NoError(t, err)
				require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(`{"id":1}`)))
				tx, err := fx.WriteTx(ctx)
				require.NoError(t, err)
				require.NoError(t, coll.Insert(tx.Context(), anyenc.MustParseJson(`{"id":2}`)))
				f := newBlockingFilter()
				held := make(chan error, 1)
				go func() {
					_, err := coll.Find(f).Count(tx.Context())
					held <- err
				}()
				<-f.entered
				ended := make(chan error, 1)
				go func() { ended <- end(tx) }()
				select {
				case err := <-ended:
					t.Fatalf("the end did not wait: %v", err)
				case <-time.After(50 * time.Millisecond):
				}
				close(f.release)
				require.NoError(t, <-held)
				require.NoError(t, <-ended)
				require.True(t, tx.Done())
				_, err = coll.Count(tx.Context())
				assert.ErrorIs(t, err, ErrTxIsUsed)
				// The writer lock is free.
				next, err := fx.WriteTx(ctx)
				require.NoError(t, err)
				require.NoError(t, next.Rollback())
				if name == "commit" {
					assertCollCount(t, coll, 2)
				} else {
					assertCollCount(t, coll, 1)
				}
			})
		}
	})

	t.Run("a read end waits for the call in progress", func(t *testing.T) {
		fx := newFixture(t)
		coll, err := fx.CreateCollection(ctx, "test")
		require.NoError(t, err)
		require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(`{"id":1}`)))
		tx, err := fx.ReadTx(ctx)
		require.NoError(t, err)
		f := newBlockingFilter()
		held := make(chan error, 1)
		go func() {
			_, err := coll.Find(f).Count(tx.Context())
			held <- err
		}()
		<-f.entered
		ended := make(chan error, 1)
		go func() { ended <- tx.Commit() }()
		select {
		case err := <-ended:
			t.Fatalf("the end did not wait: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
		close(f.release)
		require.NoError(t, <-held)
		require.NoError(t, <-ended)
		require.True(t, tx.Done())
	})
}

// A call made from inside a user callback nests in the call that runs it:
// a modifier reads through the transaction's context, the collection it
// modifies and another, inside the operation that runs it.
func TestTx_NestedCalls(t *testing.T) {
	type refMod struct {
		db         DB
		coll, refs Collection
		tx         WriteTx
	}
	// modifier derives refName from the refs collection and seen from a
	// count of coll, both read through the transaction's context.
	modifier := func(m refMod) query.Modifier {
		return query.ModifyFunc(func(a *anyenc.Arena, v *anyenc.Value) (*anyenc.Value, bool, error) {
			ref, err := m.refs.FindId(m.tx.Context(), "r")
			if err != nil {
				return nil, false, err
			}
			n, err := m.coll.Count(m.tx.Context())
			if err != nil {
				return nil, false, err
			}
			if _, err = m.db.OpenCollection(m.tx.Context(), "refs"); err != nil {
				return nil, false, err
			}
			v.Set("refName", a.NewString(string(ref.Value().GetStringBytes("name"))))
			v.Set("seen", a.NewNumberInt(n))
			return v, true, nil
		})
	}
	setup := func(t *testing.T) refMod {
		fx := newFixture(t)
		coll, err := fx.CreateCollection(ctx, "test")
		require.NoError(t, err)
		refs, err := fx.CreateCollection(ctx, "refs")
		require.NoError(t, err)
		require.NoError(t, refs.Insert(ctx, anyenc.MustParseJson(`{"id":"r","name":"ref"}`)))
		require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(`{"id":1}`)))
		tx, err := fx.WriteTx(ctx)
		require.NoError(t, err)
		return refMod{db: fx, coll: coll, refs: refs, tx: tx}
	}
	t.Run("UpdateId and UpsertId", func(t *testing.T) {
		m := setup(t)
		_, err := m.coll.UpdateId(m.tx.Context(), 1, modifier(m))
		require.NoError(t, err)
		_, err = m.coll.UpsertId(m.tx.Context(), 2, modifier(m))
		require.NoError(t, err)
		require.NoError(t, m.tx.Commit())
		for id, seen := range map[int]int{1: 1, 2: 1} {
			doc, err := m.coll.FindId(ctx, id)
			require.NoError(t, err)
			assert.Equal(t, "ref", string(doc.Value().GetStringBytes("refName")))
			assert.Equal(t, seen, doc.Value().GetInt("seen"))
		}
	})

	t.Run("bulk update", func(t *testing.T) {
		m := setup(t)
		require.NoError(t, m.coll.Insert(m.tx.Context(), anyenc.MustParseJson(`{"id":2}`)))
		res, err := m.coll.Find(nil).Update(m.tx.Context(), modifier(m))
		require.NoError(t, err)
		assert.Equal(t, 2, res.Modified)
		require.NoError(t, m.tx.Commit())
		for _, id := range []int{1, 2} {
			doc, err := m.coll.FindId(ctx, id)
			require.NoError(t, err)
			assert.Equal(t, "ref", string(doc.Value().GetStringBytes("refName")))
			assert.Equal(t, 2, doc.Value().GetInt("seen"))
		}
	})

	t.Run("iterator and aggregation inside a modifier", func(t *testing.T) {
		m := setup(t)
		require.NoError(t, m.coll.Insert(m.tx.Context(), anyenc.MustParseJson(`{"id":2,"ref":"r"}`)))
		_, err := m.coll.UpdateId(m.tx.Context(), 1, query.ModifyFunc(func(a *anyenc.Arena, v *anyenc.Value) (*anyenc.Value, bool, error) {
			iter, err := m.coll.Find(nil).Sort("-id").Iter(m.tx.Context())
			if err != nil {
				return nil, false, err
			}
			var seen int
			for iter.Next() {
				if _, err = iter.Doc(); err != nil {
					_ = iter.Close()
					return nil, false, err
				}
				seen++
			}
			if err = errors.Join(iter.Err(), iter.Close()); err != nil {
				return nil, false, err
			}
			n, err := m.coll.Aggregate(`[{"$match":{"id":2}},{"$lookup":{"localField":"ref","foreignField":"id","as":"r"}},{"$count":"n"}]`).Count(m.tx.Context())
			if err != nil {
				return nil, false, err
			}
			v.Set("seen", a.NewNumberInt(seen))
