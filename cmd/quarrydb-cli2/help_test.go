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
