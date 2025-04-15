package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	quarrydb "github.com/xavier34s/QuarryDB/v2"
	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
	_ "net/http/pprof"
)

func openConn(path string) (err error) {
	db, err := quarrydb.Open(mainCtx.Ctx(), path, nil)
	if err != nil {
		return
	}
	j, err := newJs()
	if err != nil {
		return err
	}
	conn = &Conn{db: db, js: j, pageSize: 30}
	if err = conn.makeAutocomplete(); err != nil {
		_ = db.Close()
		return
	}
	return
}

func init() {
	go http.ListenAndServe(":6060", nil)
}

var conn *Conn

type Conn struct {
	db                quarrydb.DB
	js                *js
	autocomplete      []string
	autocompleteDb    []string
	autocompleteColl  []string
	autocompleteQuery []string

	// knownColls tracks which collections are currently registered in the JS
	// context, so syncCollections can register/unregister only what changed.
	knownColls map[string]struct{}

	lastIter    quarrydb.Iterator
	lastQuery   Query
	lastPkField string

	// pageSize is how many documents a query prints before asking for "it";
	// 0 prints them all.
	pageSize int
}

func (c *Conn) closeLastIter() {
	if c.lastIter != nil {
		_ = c.lastIter.Close()
		c.lastIter = nil
	}
}

// jsIdentRe matches names usable directly as JS identifiers (db.name). Other
// names must be reached via bracket notation, e.g. db["my-coll"].
var jsIdentRe = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// collAccessor returns the JS expression used to reach a collection, falling
// back to bracket notation for names that aren't valid JS identifiers.
func collAccessor(name string) string {
	if jsIdentRe.MatchString(name) {
		return "db." + name
	}
	return "db[" + strconv.Quote(name) + "]"
}

var collCommands = []string{"insert", "find", "findOne", "findId", "deleteId", "update", "updateId", "upsert", "upsertId", "aggregate", "ensureIndex", "dropIndex", "getIndexes", "rename", "drop", "count", "stats"}

func (c *Conn) makeAutocomplete() (err error) {
	collNames, err := c.db.GetCollectionNames(mainCtx.Ctx())
	if err != nil {
		return
	}
	c.syncCollections(collNames)
	c.autocomplete = append(c.autocomplete[:0], "show collections", "show stats", "db.", "help", "it")
	c.autocompleteDb = append(c.autocompleteDb[:0], "db.createCollection(", "db.backup(", "db.quickCheck()")
	c.autocompleteQuery = append(c.autocompleteQuery[:0], "limit(", "offset(", "sort(", "hint(", "project(", "pretty()", "count()", "explain()", "delete()", "update(", "groupLimit(", "accumArrayLimit(", "memoryLimit(")
	c.autocompleteColl = c.autocompleteColl[:0]
	for _, collName := range collNames {
		accessor := collAccessor(collName)
		c.autocompleteDb = append(c.autocompleteDb, accessor+".")
		for _, cmd := range collCommands {
			c.autocompleteColl = append(c.autocompleteColl, accessor+"."+cmd+"(")
		}
	}
	return nil
}

// syncCollections registers collections newly visible in the JS context and
// unregisters ones that disappeared, so collections created or dropped by
// another client are picked up without restarting the CLI.
func (c *Conn) syncCollections(names []string) {
	if c.knownColls == nil {
		c.knownColls = make(map[string]struct{})
	}
	nameSet := make(map[string]struct{}, len(names))
	for _, name := range names {
		nameSet[name] = struct{}{}
		if _, ok := c.knownColls[name]; !ok {
			c.js.RegisterCollection(name)
			c.knownColls[name] = struct{}{}
		}
	}
	for name := range c.knownColls {
		if _, ok := nameSet[name]; !ok {
			c.js.UnregisterCollection(name)
			delete(c.knownColls, name)
		}
	}
}

func (c *Conn) Exec(cmdLine string) (result string, err error) {
	cmdLine = strings.TrimSpace(cmdLine)
	var cmd Cmd
	if strings.HasPrefix(cmdLine, "help") {
		cmd.Cmd = "help"
		cmd.Path = strings.TrimSpace(strings.TrimPrefix(cmdLine, "help"))
		return c.ExecCmd(cmd)
	}
	if strings.HasPrefix(cmdLine, "db.") || strings.HasPrefix(cmdLine, "db[") {
		// Refresh the collection registry first so collections created (or
		// dropped) by another client are visible to the JS context.
		_ = c.makeAutocomplete()
		if cmd, err = c.js.GetQuery(cmdLine); err != nil {
			return
		}
	} else {
		cmd.Cmd = cmdLine
	}
	return c.ExecCmd(cmd)
}

func (c *Conn) ExecCmd(cmd Cmd) (result string, err error) {
	if cmd.Cmd != "it" {
		c.closeLastIter()
	}
	switch cmd.Cmd {
	case "show collections":
		return c.ShowCollections()
	case "show stats":
		return c.ShowStats()
	case "quickCheck":
		return c.QuickCheck()
	case "createCollection":
		return c.CreateCollection(cmd)
	case "backup":
		return c.Backup(cmd)
	case "rename":
		return c.Rename(cmd)
	case "insert":
		return c.Insert(cmd)
	case "update":
		return c.Update(cmd)
	case "updateId":
		return c.UpdateId(cmd)
	case "upsert":
		return c.Upsert(cmd)
	case "upsertId":
		return c.UpsertId(cmd)
	case "count":
		return c.Count(cmd)
	case "stats":
		return c.Stats(cmd)
	case "find":
		return c.Find(cmd)
	case "aggregate":
		return c.Aggregate(cmd)
	case "findOne":
		return c.FindOne(cmd)
	case "findId":
		return c.FindId(cmd)
	case "deleteId":
		return c.DeleteId(cmd)
	case "ensureIndex":
		return c.EnsureIndex(cmd)
	case "dropIndex":
		return c.DropIndex(cmd)
	case "getIndexes":
		return c.GetIndexes(cmd)
	case "drop":
		return c.Drop(cmd)
	case "help":
		return c.Help(cmd)
	case "it":
		return c.IterNext()
	}
	return "", fmt.Errorf("unexpected command: %s", cmd.Cmd)
}

var helpData = map[string]string{
	"show collections": "Description: Show all collections in the database\nExample: show collections",
	"show stats":       "Description: Show database statistics\nExample: show stats",
	"quickCheck":       "Description: Perform a quick check of the database integrity\nExample: db.quickCheck()",
	"createCollection": "Description: Create a new collection\nExample: db.createCollection(\"myCollection\")",
	"backup":           "Description: Backup the database to a file\nExample: db.backup(\"backup.db\")",
	"rename":           "Description: Rename the collection\nExample: db.collection.rename(\"newName\")",
	"insert":           "Description: Insert one or more documents into a collection\nExample: db.collection.insert({id: \"1\", name: \"test\"})",
	"update":           "Description: Update documents in a collection\nExample: db.collection.update({$set: {name: \"new name\"}})",
	"updateId":         "Description: Update a document by ID with a modifier\nExample: db.collection.updateId(\"1\", {$set: {name: \"new name\"}})",
	"upsert":           "Description: Upsert documents into a collection\nExample: db.collection.upsert({id: \"1\", name: \"test\"})",
	"upsertId":         "Description: Upsert a document by ID with a modifier\nExample: db.collection.upsertId(\"1\", {$set: {name: \"new name\"}})",
	"count":            "Description: Count documents in a collection\nExample: db.collection.count()",
	"stats":            "Description: Show storage statistics for a collection (doc count, sizes, compression, per-index size and sketch distribution)\nExample: db.collection.stats()",
	"find":             "Description: Find documents in a collection. A {$text: {$search: \"...\"}} clause runs a full-text search (requires a fulltext index); results are ranked by BM25 and carry a _score field\nExample: db.collection.find({name: \"test\"}).limit(10)\nExample: db.collection.find({$text: {$search: \"zeppelin disaster\"}}).limit(10)",
	"aggregate":        "Description: Run a MongoDB-style aggregation pipeline ($match, $sort, $skip, $limit, $count, $project, $addFields/$set, $unwind, $group). Chain .pretty(), .count(), .explain(), .hint(), .groupLimit(n), .accumArrayLimit(n), .memoryLimit(bytes)\nExample: db.collection.aggregate([{$match: {status: \"published\"}}, {$unwind: \"$tags\"}, {$group: {_id: \"$tags\", n: {$count: {}}}}, {$sort: {n: -1}}])",
	"groupLimit":       "Description: Override the maximum number of unique $group keys (default 50000, negative = unlimited)\nExample: db.collection.aggregate([{$group: {_id: \"$cat\"}}]).groupLimit(200000)",
	"accumArrayLimit":  "Description: Override the maximum $push/$addToSet array length (default 10000, negative = unlimited)\nExample: db.collection.aggregate([{$group: {_id: \"$cat\", tags: {$push: \"$tag\"}}}]).accumArrayLimit(100000)",
	"memoryLimit":      "Description: Override the retained-bytes budget of blocking stages ($group, in-pipeline $sort; default 256 MiB, negative = unlimited)\nExample: db.collection.aggregate([{$group: {_id: \"$cat\"}}]).memoryLimit(1073741824)",
	"findOne":          "Description: Find one document in a collection\nExample: db.collection.findOne({id: \"1\"})",
	"findId":           "Description: Find documents by ID\nExample: db.collection.findId(\"1\", \"2\")",
	"deleteId":         "Description: Delete documents by ID\nExample: db.collection.deleteId(\"1\", \"2\")",
	"ensureIndex":      "Description: Ensure an index exists on a collection. kind: \"fulltext\" creates a full-text (BM25) index over the listed text fields, queried with find({$text: {$search: \"...\"}})\nExample: db.collection.ensureIndex({name: \"indexName\", fields: [\"fieldName\"], unique: true})\nExample: db.collection.ensureIndex({name: \"fts\", kind: \"fulltext\", fields: [\"title\", \"body\"]})",
	"dropIndex":        "Description: Drop an index from a collection\nExample: db.collection.dropIndex(\"indexName\")",
	"getIndexes":       "Description: Get all indexes on a collection\nExample: db.collection.getIndexes()",
	"drop":             "Description: Drop a collection\nExample: db.collection.drop()",
	"limit":            "Description: Limit the number of documents returned by a query\nExample: db.collection.find({}).limit(10)",
	"offset":           "Description: Skip a number of documents in a query\nExample: db.collection.find({}).offset(20)",
	"sort":             "Description: Sort the documents returned by a query\nExample: db.collection.find({}).sort(\"name\", \"-age\")",
	"hint":             "Description: Force the use of a specific index\nExample: db.collection.find({}).hint({indexName: 1})",
	"project":          "Description: Specify the fields to return in a query\nExample: db.collection.find({}).project({name: 1, age: 1})",
	"pretty":           "Description: Pretty-print the JSON output\nExample: db.collection.find({}).pretty()",
	"explain":          "Description: Show the query execution plan\nExample: db.collection.find({}).explain()",
	"delete":           "Description: Delete the documents matched by a query\nExample: db.collection.find({status: \"old\"}).delete()",
}

func (c *Conn) Help(cmd Cmd) (string, error) {
	if cmd.Path == "" {
		var sb strings.Builder
		sb.WriteString("Available commands:\n")
		sb.WriteString("  show collections\n")
		sb.WriteString("  show stats\n")
		sb.WriteString("  db\n")
		sb.WriteString("    .createCollection(name)\n")
		sb.WriteString("    .backup(path)\n")
		sb.WriteString("    .quickCheck()\n")
		sb.WriteString("    .{collection}\n")
		sb.WriteString("      .insert(doc, ...)\n")
		sb.WriteString("      .upsert(doc, ...)\n")
		sb.WriteString("      .upsertId(id, mod)\n")
		sb.WriteString("      .find(query)\n")
		sb.WriteString("        .limit(n)\n")
		sb.WriteString("        .offset(n)\n")
		sb.WriteString("        .sort(field, ...)\n")
		sb.WriteString("        .project(spec)\n")
		sb.WriteString("        .hint(spec)\n")
		sb.WriteString("        .count()\n")
		sb.WriteString("        .explain()\n")
		sb.WriteString("        .pretty()\n")
		sb.WriteString("        .update(doc)\n")
		sb.WriteString("        .delete()\n")
		sb.WriteString("      .aggregate(pipeline)\n")
		sb.WriteString("        .pretty()\n")
		sb.WriteString("        .count()\n")
		sb.WriteString("        .explain()\n")
		sb.WriteString("        .hint(spec)\n")
		sb.WriteString("        .groupLimit(n)\n")
		sb.WriteString("        .accumArrayLimit(n)\n")
		sb.WriteString("        .memoryLimit(bytes)\n")
		sb.WriteString("      .findOne(query)\n")
		sb.WriteString("      .findId(id, ...)\n")
		sb.WriteString("      .update(updateDoc)\n")
		sb.WriteString("      .updateId(id, mod)\n")
		sb.WriteString("      .deleteId(id, ...)\n")
		sb.WriteString("      .count()\n")
		sb.WriteString("      .stats()\n")
		sb.WriteString("      .ensureIndex(indexDef)\n")
		sb.WriteString("      .dropIndex(name)\n")
		sb.WriteString("      .getIndexes()\n")
		sb.WriteString("      .rename(newName)\n")
		sb.WriteString("      .drop()\n")
		sb.WriteString("\nUse \"help {command}\" for more information on a specific command.")
		return sb.String(), nil
	}

	if help, ok := helpData[cmd.Path]; ok {
		return help, nil
	}

	// Try to match without "db.collection." or "db." prefix if the user typed that
	cleanCmd := cmd.Path
	if strings.HasPrefix(cleanCmd, "db.") {
		parts := strings.Split(cleanCmd, ".")
		if len(parts) > 1 {
			cleanCmd = parts[len(parts)-1]
		}
	}
	if help, ok := helpData[cleanCmd]; ok {
		return help, nil
	}

	return "", fmt.Errorf("no help available for command: %s", cmd.Path)
}

func (c *Conn) Complete(line string) (result []string) {
	lowerLine := strings.ToLower(line)
	if strings.HasPrefix(lowerLine, "help ") {
		prefix := line[:5]
		toComplete := strings.ToLower(line[5:])
		for cmd := range helpData {
