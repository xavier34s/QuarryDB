package test

// Test fixture and shared assertions for the black-box quarrydb suites.
// Everything here drives the library through its exported API only.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	quarrydb "github.com/xavier34s/QuarryDB/v2"
	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

var ctx = context.Background()

func newFixture(t testing.TB, c ...*quarrydb.Config) *fixture {
	if os.Getenv("quarrydb_TEST_INMEMORY") == "1" {
		var conf *quarrydb.Config
		if len(c) != 0 {
			conf = c[0]
		}
		if conf == nil {
			conf = &quarrydb.Config{}
		}
		conf.InMemory = true
		db, err := quarrydb.Open(ctx, ":memory:", conf)
		require.NoError(t, err)
		fx := &fixture{DB: db, t: t}
		t.Cleanup(fx.finish)
		return fx
	}
	tmpDir, err := os.MkdirTemp("", "quarrydb-*")
	require.NoError(t, err)
	return newFixturePath(t, tmpDir, c...)
}

func newFixturePath(t testing.TB, tmpDir string, c ...*quarrydb.Config) *fixture {
	var conf *quarrydb.Config
	if len(c) != 0 {
		conf = c[0]
	}

	db, err := quarrydb.Open(ctx, filepath.Join(tmpDir, "quarrydb-test.db"), conf)
	require.NoError(t, err)

	fx := &fixture{
		DB:     db,
		tmpDir: tmpDir,
		t:      t,
	}
	t.Cleanup(fx.finish)
	return fx
}

type fixture struct {
	quarrydb.DB
	tmpDir string
	t      testing.TB
}

func (fx *fixture) finish() {
	closeErr := fx.Close()
	if !errors.Is(closeErr, quarrydb.ErrDBIsClosed) {
		require.NoError(fx.t, closeErr)
	}
	if fx.tmpDir != "" {
		_ = os.RemoveAll(fx.tmpDir)
	}
}

// assertCollCount counts through Collection.Count, which reads the namespace
// directly. For the planner's count see assertCollCountInTx or assertQueryCount.
func assertCollCount(t interface {
	Helper()
	Errorf(format string, args ...any)
}, coll quarrydb.Collection, expected int) {
	t.Helper()
	count, err := coll.Count(context.Background())
	if err != nil {
		t.Errorf("count error: %v", err)
