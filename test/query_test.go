package test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	_ "net/http/pprof"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fastjson"

	quarrydb "github.com/xavier34s/QuarryDB/v2"
	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// quarrydb_TEST_PPROF=<addr> serves net/http/pprof for the run. Off by
// default: an unconditional listener collides between concurrent runs and
// hides the bind error.
func init() {
	addr := os.Getenv("quarrydb_TEST_PPROF")
	if addr == "" {
		return
	}
	go func() {
		if err := http.ListenAndServe(addr, nil); err != nil {
			fmt.Fprintf(os.Stderr, "pprof listener on %s: %v\n", addr, err)
		}
	}()
}

func TestQueries(t *testing.T) {
	dataDir := "data"
	err := filepath.WalkDir(dataDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".json") {
			return nil
		}
		// Compute relative path from dataDir and strip .json extension
		rel, err := filepath.Rel(dataDir, path)
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(rel, ".json")
		t.Run(name, func(t *testing.T) {
			testFile(t, path)
		})
		return nil
	})
	require.NoError(t, err)
}

func TestCollection_ReadUncommitted(t *testing.T) {
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "test")
	require.NoError(t, err)
