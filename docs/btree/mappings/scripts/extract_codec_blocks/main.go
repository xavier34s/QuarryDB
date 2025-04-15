// Extracts every SQLCipher codec hook block from ../sqlcipher/src and writes
// docs/btree/mappings/sqlcipher_codec_blocks.gen.json so mappings_diff can
// surface any block that has no corresponding row in the hand-edited
// sqlcipher_codec.json.
//
// A "codec block" is a preprocessor block guarded on SQLITE_HAS_CODEC:
//
//	#if defined(SQLITE_HAS_CODEC)   |   #ifdef SQLITE_HAS_CODEC   |   #if SQLITE_HAS_CODEC
//	  ... body ...
//	#endif
//
// Block boundaries are file:start-end where start = the `#if[def]` line and
// end = the matching `#endif` line, inclusive. Nested `#if` directives inside
// the body are tracked so the outermost matching `#endif` closes the block.
//
// Each emitted record also carries a heuristic `context` (the enclosing
// top-level function name when the block falls inside one, otherwise
// "(file scope)") so downstream tools and human reviewers can locate the
// block at a glance without re-reading the source.
//
// Run from the repo root:
//
//	go run ./docs/btree/mappings/scripts/extract_codec_blocks \
//	    -src ../sqlcipher/src \
//	    -out docs/btree/mappings/sqlcipher_codec_blocks.gen.json
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Block records one #if[def] SQLITE_HAS_CODEC ... #endif region.
//
// File is the basename relative to the sqlcipher src dir (e.g. "wal.c") so
// keys stay short and stable when the absolute path changes.
type Block struct {
	File    string `json:"file"`
	Start   int    `json:"start"`
	End     int    `json:"end"`
	Context string `json:"context"`
}

// Key returns the "file.c:start-end" string used as the row key in
// sqlcipher_codec.json.
func (b Block) Key() string {
	return fmt.Sprintf("%s:%d-%d", b.File, b.Start, b.End)
}

func main() {
	src := flag.String("src", "../sqlcipher/src", "directory with SQLCipher C sources")
	out := flag.String("out", "docs/btree/mappings/sqlcipher_codec_blocks.gen.json", "output JSON")
	skipPatterns := flag.String("skip", defaultSkipGlobs,
		"comma-separated glob patterns (basename) to skip — files outside the btree port's scope")
	flag.Parse()

	skip := parseSkip(*skipPatterns)

	files, err := listCFiles(*src, skip)
	if err != nil {
		log.Fatalf("list %s: %v", *src, err)
	}

	var blocks []Block
	for _, f := range files {
		path := filepath.Join(*src, f)
		bs, err := scanFile(path, f)
		if err != nil {
			log.Fatalf("scan %s: %v", path, err)
		}
		blocks = append(blocks, bs...)
	}

	sort.Slice(blocks, func(i, j int) bool {
		if blocks[i].File != blocks[j].File {
			return blocks[i].File < blocks[j].File
		}
		return blocks[i].Start < blocks[j].Start
	})

	if err := writeJSON(*out, blocks); err != nil {
		log.Fatalf("write %s: %v", *out, err)
	}
	fmt.Printf("wrote %s (%d blocks across %d files)\n", *out, len(blocks), len(files))
}

// defaultSkipGlobs lists basename globs that are definitively out of scope
// for the btree port. Anything not matching one of these is scanned by
// default — the goal is "don't silently drop a new SQLCipher hook"; any
// false positive lands in the gen.json and the differ surfaces it for
// human triage.
//
//	crypto_*.c    — alternate cipher implementations (quarrydb users supply
//	                their own Codec via the Options.Codec interface)
//	sqlcipher.{c,h} — SQLCipher's own context-management API; not exposed
//	                  by the btree layer
//	tclsqlite.c   — TCL bindings (not part of the Go port)
//	test*.c       — test harness sources (not API)
const defaultSkipGlobs = "crypto_*.c,sqlcipher.c,sqlcipher.h,tclsqlite.c,test*.c"

func parseSkip(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func skipMatch(name string, patterns []string) bool {
	for _, p := range patterns {
		if ok, _ := filepath.Match(p, name); ok {
			return true
		}
	}
	return false
}
