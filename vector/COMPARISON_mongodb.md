# Comparison: this spike vs MongoDB Atlas Vector Search

Branch `btree-vector-search`. Companion to [README.md](./README.md),
[DELETE_UPDATE.md](./DELETE_UPDATE.md), and
[COMPARISON_pgvector.md](./COMPARISON_pgvector.md).

MongoDB is the most relevant comparison for quarrydb's **external design**:
both are **document stores with a MongoDB-style query language** (quarrydb ships
`$in`/`$inc`/comparison/logical operators). So MongoDB is the natural template
for *how a vector index is exposed and queried* on a collection — even though,
as it turns out, its *internal* architecture is **further** from quarrydb than
pgvector's is.

Facts below are sourced from MongoDB's docs (`$vectorSearch`, vector-search-type,
automated-embedding, vector-quantization), the "now source-available" mongot
engineering post, Apache Lucene's `Lucene99HnswVectorsFormat`, and Elastic/Lucene
HNSW write-ups (see Sources).

---

## The headline: closest in API, furthest in architecture

| | This spike (in quarrydb) | MongoDB Atlas Vector Search |
|--|---------------------------|-----------------------------|
| Process model | **Single process, embedded** — index lives in the same engine as the data | **Two processes**: `mongod` (docs, WiredTiger) + **`mongot`** (vectors, Apache Lucene) |
| Index ↔ data sync | **Synchronous, same transaction** | **Asynchronous** — `mongot` tails the change stream / oplog |
| Consistency | **Read-your-writes** possible | **Eventually consistent** — a just-written doc isn't immediately searchable |
| Query | one engine, one hop | two-hop: `mongot` returns ids+scores → `mongod` fetches docs |

This is the crux. Atlas deliberately **disaggregates** vector search into a
separate Lucene process to keep indexing off the transaction commit path — at the
cost of eventual consistency. quarrydb, like pgvector-in-Postgres, is
**single-process and embedded**, so it can offer **synchronous, read-your-writes
vector indexing in the same write transaction** — a guarantee Atlas trades away.
For an embedded store this is a real, marketable advantage.

So: borrow MongoDB's **external API**, but keep quarrydb's **single-process,
transactional internals** (our in-memory arena, or the pgvector-style
btree-paged Option B from the pgvector comparison).

---

## External design — what quarrydb should borrow from MongoDB

This is the part the API should mirror, because users already think in this
shape:

- **Index definition on a field** — MongoDB: `{ type: "vector", path, numDimensions,
  similarity: euclidean|cosine|dotProduct, quantization: none|scalar|binary }`.
  quarrydb equivalent: a vector index type alongside its existing compound/unique
  indexes, declaring the vector field, dim, metric (we already have L2/Cosine/Dot).
- **A query stage, not a magic operator** — MongoDB's `$vectorSearch` aggregation
  stage: `{ queryVector, path, numCandidates, limit, filter, exact }`.
  - `numCandidates` is MongoDB's name for the HNSW `efSearch` knob (recommended
    ~10–20× `limit`). We expose `EfSearch` directly — same concept.
  - `exact: true` falls back to **ENN** (brute force) for guaranteed-correct
    results on small/filtered sets. **We already have `Brute` for exactly this** —
