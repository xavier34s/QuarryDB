// Command vectorbench is a self-contained benchmark for the experimental
// quarrydb vector (HNSW) search package. It builds to a single static,
// CGO-free binary you can copy to slow/low-power hardware and run without the
// repo, a network, or the test harness.
//
//	go build -o vectorbench ./cmd/vectorbench      # build for the host
//	GOOS=linux GOARCH=amd64 go build -o vectorbench ./cmd/vectorbench   # cross
//	./vectorbench -n 20000 -dim 768                # run a small sweep
//	./vectorbench -h                               # all flags
//
// It reports CPU/SIMD info, distance-kernel throughput (scalar vs SIMD), HNSW
// build rate, recall vs exact brute force, and query latency / RAM for the
// in-memory arena, the btree-paged index, and the route-in-RAM + paged-rerank
// hybrid — the same numbers as the OPTION_B / mddata measurements, on whatever
// box you run it on.
package main

import (
	"flag"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/vector"
)

func main() {
	var (
		n       = flag.Int("n", 20000, "number of documents/vectors")
		dim     = flag.Int("dim", 768, "embedding dimension")
		ef      = flag.Int("ef", 64, "efSearch (HNSW candidate-list size)")
		k       = flag.Int("k", 10, "k nearest neighbours per query")
		queries = flag.Int("queries", 200, "queries used for recall + latency")
		seed    = flag.Int64("seed", 2024, "dataset RNG seed")
		metric  = flag.String("metric", "cosine", "distance metric: cosine|l2|dot")
		paged   = flag.Bool("paged", true, "also measure the btree-paged and hybrid indexes")
		recall  = flag.Bool("recall", true, "measure recall vs exact brute force (O(n) per query)")
		dbPath  = flag.String("db", "", "on-disk btree path: first run builds+persists, re-run reopens cold from disk")
		cache   = flag.Int("cache", 0, "btree page-cache size in pages (0=default 5000); use a small value to force disk I/O")
	)
	flag.Parse()

	m := parseMetric(*metric)
	hr := "------------------------------------------------------------"

	fmt.Println(hr)
	fmt.Println(" quarrydb vectorbench")
	fmt.Println(hr)
	fmt.Printf(" go=%s  os/arch=%s/%s  cpus=%d\n", runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU())
	fmt.Printf(" SIMD distance acceleration (asm): %v\n", vector.SIMD())
	fmt.Printf(" config: n=%d dim=%d metric=%s ef=%d k=%d queries=%d\n", *n, *dim, m, *ef, *k, *queries)
	fmt.Println(hr)

	// 1. distance kernels --------------------------------------------------
	distanceBench(*dim)

	// disk mode: build-and-persist on first run, reopen-cold on re-run.
	if *dbPath != "" {
		runDisk(*dbPath, *cache, *n, *dim, *ef, *k, *queries, *seed, m, *recall)
		return
	}

	// 2. dataset -----------------------------------------------------------
	t0 := time.Now()
	fmt.Printf("\n[1/4] generating %d markdown docs + embeddings (dim %d) ...\n", *n, *dim)
	vecs, ids, _, avgBytes := vector.GenMDDataset(*n, *dim, *seed)
	qVecs, _, _, _ := vector.GenMDDataset(*queries, *dim, *seed+1)
	rawMiB := float64(*n**dim*4) / (1 << 20)
	fmt.Printf("      done in %s — avg %.0f B/doc, ~%.0f MiB corpus, %.1f MiB raw vectors\n",
		time.Since(t0).Round(time.Millisecond), avgBytes, float64(*n)*avgBytes/(1<<20), rawMiB)

	// 3. build -------------------------------------------------------------
	fmt.Printf("\n[2/4] building in-memory HNSW ...\n")
	tb := time.Now()
	g := vector.NewFlatHNSW(*dim, m, 1)
	g.EfSearch = *ef
	for i := range vecs {
		g.Add(ids[i], vecs[i])
		if *n >= 10 && i%(*n/10) == 0 && i > 0 {
			fmt.Printf("      %3d%%  (%s)\n", 100*i/(*n), time.Since(tb).Round(time.Millisecond))
		}
	}
	buildDur := time.Since(tb)
	fmt.Printf("      built %d in %s  (%.0f docs/s)\n", *n, buildDur.Round(time.Millisecond), float64(*n)/buildDur.Seconds())

	// 4. recall ------------------------------------------------------------
	if *recall {
		fmt.Printf("\n[3/4] recall vs exact brute force (%d queries) ...\n", *queries)
		brute := vector.NewBrute(*dim, m)
		for i := range vecs {
			brute.Add(ids[i], vecs[i])
		}
		truth := make([][]vector.SearchResult, *queries)
		for i := 0; i < *queries; i++ {
			truth[i] = brute.Search(qVecs[i], *k)
