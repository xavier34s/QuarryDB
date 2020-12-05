package btree

import "os"

// File abstracts *os.File for testability. All methods map 1:1 to *os.File.
type File interface {
