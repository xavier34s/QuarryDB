package main

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_Js(t *testing.T) {
	j, err := newJs()
	require.NoError(t, err)

	j.RegisterCollection("coll")

	var assertCmd = func(t *testing.T, line string, exp Cmd) {
		cmd, err := j.GetQuery(line)
		require.NoError(t, err)
		assert.Equal(t, exp, cmd)
	}

	t.Run("createCollection", func(t *testing.T) {
		assertCmd(t, `db.createCollection("collName")`, Cmd{
			Cmd:        "createCollection",
			Collection: "collName",
		})
	})
	t.Run("backup", func(t *testing.T) {
		assertCmd(t, `db.backup("backupPath")`, Cmd{
			Cmd:  "backup",
			Path: "backupPath",
		})
	})
	t.Run("count", func(t *testing.T) {
		assertCmd(t, `db.coll.count()`, Cmd{
			Cmd:        "count",
			Collection: "coll",
		})
	})
	t.Run("stats", func(t *testing.T) {
		assertCmd(t, `db.coll.stats()`, Cmd{
			Cmd:        "stats",
			Collection: "coll",
		})
	})
	t.Run("find", func(t *testing.T) {
		assertCmd(t, `db.coll.find()`, Cmd{
			Cmd:        "find",
			Collection: "coll",
			Query: Query{
				Find: json.RawMessage(`{}`),
			},
		})
	})
	t.Run("find with limit offset sort", func(t *testing.T) {
		assertCmd(t, `db.coll.find({a:"b"}).limit(1).offset(2).sort("a", "-b")`, Cmd{
			Cmd:        "find",
			Collection: "coll",
			Query:      Query{Find: json.RawMessage(`{"a":"b"}`), Limit: 1, Offset: 2, Sort: []string{"a", "-b"}},
		})
	})
	t.Run("find count", func(t *testing.T) {
		assertCmd(t, `db.coll.find({a:"b"}).count()`, Cmd{
			Cmd:        "find",
			Collection: "coll",
			Query:      Query{Find: json.RawMessage(`{"a":"b"}`), Count: true},
		})
	})
	t.Run("find explain", func(t *testing.T) {
		assertCmd(t, `db.coll.find({a:"b"}).explain()`, Cmd{
			Cmd:        "find",
			Collection: "coll",
			Query:      Query{Find: json.RawMessage(`{"a":"b"}`), Explain: true},
		})
	})
