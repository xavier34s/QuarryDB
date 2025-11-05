package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	quarrydb "github.com/xavier34s/QuarryDB/v2"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/spf13/pflag"
)

// helpForAgentEnv is set to 1 by tools that hand a command's --help to a
// language model; the help then adds a section on scripting the CLI.
const helpForAgentEnv = "HELP_FOR_AGENT"

// printUsage is the short reminder printed on a usage error.
func printUsage() {
	fmt.Fprintf(os.Stderr, "Usage:\n%s path/to/dbFile.db  [flags]\nFlags:\n", os.Args[0])
	pflag.PrintDefaults()
	fmt.Fprintf(os.Stderr, "Run %s --help for the command reference.\n", os.Args[0])
}

// helpExample is a command shown in the help, with a line of the output it
// produces on the example data (help_test.go runs every one of them).
type helpExample struct {
	cmd, out string
}

var helpExamples = []helpExample{
	{`db.orders.find({"status":"paid","total":{"$gt":20}}).sort("-total").project({"total":1})`, `{"id":"o1","total":42.5}`},
	{`db.orders.find({"items":"pen"}).count()`, `4`},
	{`db.orders.find({"placed":{"$gte":"2026-09-01"}}).count()`, `4`},
	{`db.orders.aggregate([{"$unwind":"$items"},{"$group":{"_id":"$items","n":{"$count":{}}}},{"$sort":{"n":-1}}])`, `{"id":"pen","n":4}`},
	{`db.orders.aggregate([{"$group":{"_id":"$status","total":{"$sum":"$total"}}},{"$project":{"id":1,"total":{"$round":["$total",1]}}}])`, `{"id":"open","total":111.9}`},
	{`db.orders.updateId("o2", {"$set":{"status":"paid"}})`, `matched: 1, modified: 1`},
	{`db.orders.find({"status":"cancelled"}).delete()`, `Deleted:	1`},
}

// helpJoinExample groups one collection and looks up another per line: the
// way to combine collections, which cannot be joined in a query.
const helpJoinExample = `{name} shop.db -e 'db.orders.aggregate([{"$group":{"_id":"$customerId","spent":{"$sum":"$total"}}}])' |
while read -r row; do
  cid=$(echo "$row" | sed 's/.*"id":"\([^"]*\)".*/\1/')
  name=$({name} shop.db -e "db.customers.findId(\"$cid\").project({\"name\":1})" | sed -n 's/.*"name":"\([^"]*\)".*/\1/p')
  echo "$name $row"   # Ada {"id":"c1","spent":142.4}
done`

const helpText = `{name} queries and edits an quarrydb database.

Usage:
  {name} <file.db>
