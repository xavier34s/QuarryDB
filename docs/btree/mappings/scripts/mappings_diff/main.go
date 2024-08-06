// Reports drift between the freshly-extracted allowlists (*.gen.json) and the
// hand-edited mapping inputs (go_to_sqlite.json, sqlite_skip.json,
// sqlcipher_codec.json). Designed as the first step after a regen — surfaces
// what needs human triage before build_mappings is run with its strict checks.
//
// Run from the repo root, after extract_funcs + extract_codec_blocks:
//
//	go run ./docs/btree/mappings/scripts/extract_funcs
//	go run ./docs/btree/mappings/scripts/extract_codec_blocks
//	go run ./docs/btree/mappings/scripts/mappings_diff
//	go run ./docs/btree/mappings/scripts/build_mappings
//
// Reports six buckets:
//
//	+ go     new Go funcs that need a row in go_to_sqlite.json
//	- go     rows in go_to_sqlite.json whose Go func no longer exists
//	+ c      new SQLite funcs (in neither go_to_sqlite cites nor sqlite_skip)
//	- c      SQLite funcs cited or skipped that no longer exist upstream
//	+ codec  new SQLCipher codec blocks that need a row in sqlcipher_codec.json
//	- codec  rows in sqlcipher_codec.json whose block no longer exists upstream
//
// Always exits 0; intended for triage, not gating.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type FuncEntry struct {
	File string `json:"file"`
	Func string `json:"func"`
}

type Row struct {
	SQLite []string `json:"sqlite"`
	Note   string   `json:"note"`
}

type SkipGroup struct {
	Group string      `json:"group"`
	Funcs []FuncEntry `json:"funcs"`
}

// CodecBlock matches the records emitted by extract_codec_blocks.
type CodecBlock struct {
	File    string `json:"file"`
	Start   int    `json:"start"`
	End     int    `json:"end"`
	Context string `json:"context"`
}

// Key returns the same string used as the row key in sqlcipher_codec.json:
// "<file>:<start>-<end>".
func (b CodecBlock) Key() string {
	return fmt.Sprintf("%s:%d-%d", b.File, b.Start, b.End)
}

// CodecRow matches the value shape of sqlcipher_codec.json's hand-edited rows.
type CodecRow struct {
	Code []string `json:"code"`
	Note string   `json:"note"`
}

func main() {
	dir := flag.String("dir", "docs/btree/mappings", "directory holding all mapping files")
	flag.Parse()

	goActual := loadFuncSet(filepath.Join(*dir, "any_store_funcs.gen.json"))
	cActual := loadFuncSet(filepath.Join(*dir, "sqlite_funcs.gen.json"))
	forward := loadForward(filepath.Join(*dir, "go_to_sqlite.json"))
	skipped := loadSkipSet(filepath.Join(*dir, "sqlite_skip.json"))
	codecActual, codecCtx := loadCodecBlocks(filepath.Join(*dir, "sqlcipher_codec_blocks.gen.json"))
	codecMapped := loadCodecMap(filepath.Join(*dir, "sqlcipher_codec.json"))

	// Forward map keys = Go funcs we have rows for.
	goMapped := map[string]bool{}
	cCited := map[string]bool{}
	stubRows := 0
	for k, r := range forward {
		goMapped[k] = true
		if len(r.SQLite) == 0 {
			stubRows++
		}
		for _, c := range r.SQLite {
			cCited[c] = true
		}
	}

	// SQLite "accounted for" = cited by some Go row OR explicitly skipped.
	cAccounted := map[string]bool{}
	for k := range cCited {
		cAccounted[k] = true
	}
	for k := range skipped {
