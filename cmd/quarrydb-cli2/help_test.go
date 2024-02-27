package main

import (
	"path/filepath"
	"strings"
	"testing"

	quarrydb "github.com/xavier34s/QuarryDB/v2"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// helpExampleData is the shop.db the help examples describe.
var helpExampleData = []string{
	`db.createCollection("customers")`,
	`db.createCollection("orders")`,
	`db.customers.insert({"id":"c1","name":"Ada","city":"Berlin"},{"id":"c2","name":"Bo","city":"Paris"},{"id":"c3","name":"Cy","city":"Berlin"})`,
	`db.orders.insert(` +
		`{"id":"o1","customerId":"c1","status":"paid","total":42.5,"items":["pen","ink"],"placed":"2026-08-30"},` +
		`{"id":"o2","customerId":"c2","status":"open","total":12,"items":["pen"],"placed":"2026-09-02"},` +
		`{"id":"o3","customerId":"c1","status":"open","total":99.9,"items":["desk","pen"],"placed":"2026-09-05"},` +
		`{"id":"o4","customerId":"c3","status":"cancelled","total":5,"items":["ink"],"placed":"2026-09-06"},` +
		`{"id":"o5","customerId":"c2","status":"paid","total":30,"items":["paper","pen"],"placed":"2026-09-10"})`,
}

func helpOutput(forAgent bool) string {
	var b strings.Builder
	printHelp(&b, "quarrydb-cli2", forAgent)
	return b.String()
