// Extended-JSON type constructors (decoded on the Go side by extjson.go).
// They serialize via JSON.stringify to type wrappers that carry anyenc's
// non-JSON value types through the JSON transport, MongoDB-shell style:
//   ObjectId("665f…")  -> {"$oid": "665f…"}      (12-byte object id)
//   BinData("iVBO…")   -> {"$binary": "iVBO…"}   (base64-encoded bytes)
//   Vector([0.1, 0.2]) -> {"$vector": [0.1, 0.2]} (float32 embedding)
function ObjectId(hex) {
    return {"$oid": hex};
}

function BinData(base64) {
    return {"$binary": base64};
}

function Vector(values) {
    return {"$vector": values};
}

// Knn builds the $knn ANN clause for a vector-indexed field:
//   db.docs.find({emb: Knn([0.1, 0.2], 10)})
//   db.docs.find({emb: Knn(vec, 10, {ef: 200, index: "emb"})})
// A bare Vector([...]) equality on a vector-indexed field is no longer an ANN
// query (it errors, ErrLegacyVectorClause) — the k must be stated.
function Knn(queryVec, k, opts) {
    var clause = {"$query": queryVec, "$k": k};
    if (opts && opts.ef !== undefined) {
        clause["$ef"] = opts.ef;
    }
    if (opts && opts.index !== undefined) {
        clause["$index"] = opts.index;
    }
    return {"$knn": clause};
}

function DB() {}

DB.prototype.createCollection = function (name) {
    return {
        result: function () {
            return JSON.stringify({
                cmd: 'createCollection',
                collection: name,
            })
        }
    }
}

DB.prototype.quickCheck = function () {
    return {
        result: function () {
            return JSON.stringify({
                cmd: 'quickCheck',
            })
        }
    }
}

DB.prototype.backup = function (path) {
    return {
        result: function () {
            return JSON.stringify({
                cmd: 'backup',
                path: path,
            })
        }
    }
}

function Query(name) {
    this.collection = name;
    this.cmd = "find";
    this.query = {};
}

Query.prototype.reset = function () {
    this.query = {};
    this.cmd = "find";
    delete this.documents;
}

Query.prototype.limit = function (limit) {
    this.query.limit = limit;
    return this
}

Query.prototype.offset = function (offset) {
    this.query.offset = offset;
    return this
}

Query.prototype.sort = function (limit) {
    this.query.sort = Array.prototype.slice.call(arguments);
    return this
}

Query.prototype.hint = function (hint) {
    this.query.hint = hint;
    return this
}

Query.prototype.groupLimit = function (n) {
    this.query.groupLimit = n;
    return this
}

Query.prototype.accumArrayLimit = function (n) {
    this.query.accumArrayLimit = n;
    return this
}

Query.prototype.memoryLimit = function (bytes) {
    this.query.memoryLimit = bytes;
    return this
}

Query.prototype.project = function (project) {
    this.query.project = project;
    return this
}

Query.prototype.pretty = function () {
    this.query.pretty = true;
    return this
}

Query.prototype.count = function () {
    this.query.count = true;
    var res = JSON.stringify(this);
    this.query = {};
    return {
        result: function () {
            return res
        }
