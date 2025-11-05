# vectorbench

A self-contained benchmark for the experimental quarrydb vector (HNSW) search
package. Builds to a single **static, CGO-free** binary you can copy to slow or
low-power hardware and run without the repo, a network, or the Go toolchain on
the target.

## Build

```bash
# for the host
go build -o vectorbench ./cmd/vectorbench

# cross-compile (no CGO, so this just works from any host)
GOOS=linux GOARCH=amd64 go build -o vectorbench ./cmd/vectorbench
```

The result is a ~4 MB statically-linked ELF with no dynamic dependencies — copy
it to the target box and run it.

## Run

```bash
./vectorbench                       # defaults: n=20000 dim=768 cosine ef=64
./vectorbench -n 75000              # realistic scale
./vectorbench -n 5000 -recall=false # quick, skip the O(n) brute ground truth
./vectorbench -dim 384 -metric l2   # other embedding widths / metrics
./vectorbench -h                    # all flags
```

### Flags

| flag | default | meaning |
|------|---------|---------|
| `-n` | 20000 | number of documents/vectors |
| `-dim` | 768 | embedding dimension |
| `-ef` | 64 | efSearch (HNSW candidate-list size) |
| `-k` | 10 | neighbours per query |
| `-queries` | 200 | queries for recall + latency |
| `-metric` | cosine | `cosine` \| `l2` \| `dot` |
