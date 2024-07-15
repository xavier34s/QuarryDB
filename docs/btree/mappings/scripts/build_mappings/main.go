// Rebuilds the derived mapping artifacts from go_to_sqlite.json.
//
// Inputs (all under docs/btree/mappings/):
//
//	go_to_sqlite.json         — authoritative forward map, keyed by "<go_file>:<func>"
//	any_store_funcs.gen.json  — canonical Go-func list
//	sqlite_funcs.gen.json     — canonical SQLite-func allowlist
//
// Outputs (all under docs/btree/mappings/):
//
//	sqlite_to_go.gen.json           — reverse map, keyed by "<sqlite_file>:<func>", value is
//	                                  the list of Go citers (empty list when uncited)
//	sqlite_funcs_unmapped.gen.json  — subset of sqlite_funcs.gen.json whose funcs are uncited
//
// go_to_sqlite.json is rewritten in place with deterministic key ordering (the order of
// any_store_funcs.gen.json) and sorted cite lists.
// Run from the repo root:
//
//	go run ./docs/btree/mappings/scripts/build_mappings
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
)

type Row struct {
	SQLite []string `json:"sqlite"`
	Note   string   `json:"note"`
}

type FuncEntry struct {
	File string `json:"file"`
	Func string `json:"func"`
}

func main() {
	var (
		dir = flag.String("dir", "docs/btree/mappings", "directory holding all mapping files (inputs and outputs)")
	)
	flag.Parse()

	goList, err := loadFuncs(filepath.Join(*dir, "any_store_funcs.gen.json"))
	if err != nil {
		log.Fatalf("load go funcs: %v", err)
	}
	cList, err := loadFuncs(filepath.Join(*dir, "sqlite_funcs.gen.json"))
	if err != nil {
		log.Fatalf("load sqlite funcs: %v", err)
	}
	sqliteAllow := map[string]bool{}
	for _, e := range cList {
		sqliteAllow[e.File+":"+e.Func] = true
	}

	outDir := *dir
	forwardPath := filepath.Join(outDir, "go_to_sqlite.json")

	forward, err := loadForward(forwardPath)
	if err != nil {
		log.Fatalf("load %s: %v", forwardPath, err)
	}

	// Coverage check: every Go func in any_store_funcs.gen.json must appear.
	var missing []string
