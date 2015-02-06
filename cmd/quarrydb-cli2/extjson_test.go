package main

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Test_ExtJSON_EndToEnd exercises the full MongoDB-style Extended-JSON round
// trip through the CLI: insert a document with objectID / binary / vector
// fields, look it up by its objectID id, and confirm the output renders the
