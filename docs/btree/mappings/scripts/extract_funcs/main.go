// Extracts function lists from two sources and writes them to JSON files:
//
//	docs/btree/mappings/sqlite_funcs.gen.json     — functions from SQLite C sources (btree/wal/pager/pcache/os_unix shm bits)
//	docs/btree/mappings/any_store_funcs.gen.json  — functions from internal/btree Go sources
//
// Run from the repo root:
//
//	go run ./docs/btree/mappings/scripts/extract_funcs \
//	    -c   ../sqlitec/src \
//	    -go  ./internal/btree \
//	    -out-c  docs/btree/mappings/sqlite_funcs.gen.json \
//	    -out-go docs/btree/mappings/any_store_funcs.gen.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type Entry struct {
	File string `json:"file"`
	Func string `json:"func"`
}

func main() {
	var (
		cDir    = flag.String("c", "../sqlitec/src", "directory with SQLite C sources")
		goDir   = flag.String("go", "./internal/btree", "directory with Go sources")
		outC    = flag.String("out-c", "docs/btree/mappings/sqlite_funcs.gen.json", "output JSON for C")
		outGo   = flag.String("out-go", "docs/btree/mappings/any_store_funcs.gen.json", "output JSON for Go")
		cFiles  = flag.String("c-files", "btree.c,btree.h,btreeInt.h,wal.c,wal.h,pager.c,pager.h,pcache.c,pcache.h,pcache1.c,memdb.c,backup.c,util.c,os_unix.c,os_win.c", "comma-separated C files to scan (relative to -c)")
		shmOnly = flag.Bool("shm-filter-os", true, "for os_unix.c/os_win.c, keep only shm-related functions")
	)
	flag.Parse()

	cEntries, err := scanC(*cDir, strings.Split(*cFiles, ","), *shmOnly)
	if err != nil {
		log.Fatalf("scanC: %v", err)
	}
	if err := writeJSON(*outC, cEntries); err != nil {
		log.Fatalf("write %s: %v", *outC, err)
	}

	goEntries, err := scanGo(*goDir)
	if err != nil {
		log.Fatalf("scanGo: %v", err)
	}
	if err := writeJSON(*outGo, goEntries); err != nil {
		log.Fatalf("write %s: %v", *outGo, err)
	}

	fmt.Printf("wrote %s (%d funcs) and %s (%d funcs)\n",
		*outC, len(cEntries), *outGo, len(goEntries))
}

func writeJSON(path string, entries []Entry) error {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].File != entries[j].File {
			return entries[i].File < entries[j].File
		}
		return entries[i].Func < entries[j].Func
	})
	b, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// --- Go extraction --------------------------------------------------------

func scanGo(dir string) ([]Entry, error) {
	var out []Entry
	fset := token.NewFileSet()
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name := filepath.Base(path)
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			fname := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) > 0 {
				fname = recvTypeString(fn.Recv.List[0].Type) + "." + fname
			}
			out = append(out, Entry{File: name, Func: fname})
		}
		return nil
	})
	return out, err
}

func recvTypeString(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return "*" + recvTypeString(t.X)
	case *ast.IndexExpr:
		return recvTypeString(t.X)
	case *ast.IndexListExpr:
		return recvTypeString(t.X)
	}
