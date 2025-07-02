//go:build js && wasm

package main

import (
	"context"
	"fmt"
	"syscall/js"

	quarrydb "github.com/xavier34s/QuarryDB/v2"
	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

const smokeDBPath = "/quarrydb-smoke/smoke.db"

func main() {
	console := js.Global().Get("console")
	logf := func(msg string) {
		if !console.IsUndefined() && !console.IsNull() {
			console.Call("log", msg)
		}
	}
	errf := func(msg string) {
		if !console.IsUndefined() && !console.IsNull() {
			console.Call("error", msg)
		}
	}

	backend := DetectVFS()

	if err := runSmoke(); err != nil {
		errf(fmt.Sprintf("quarrydb wasm smoke FAILED (backend=%s): %v", backend, err))
	} else {
		logf(fmt.Sprintf("quarrydb wasm smoke ok, backend=%s", backend))
	}

	// Keep the wasm runtime alive so JS callers can inspect state.
	<-make(chan struct{})
}

func runSmoke() error {
	ctx := context.Background()

	db, err := quarrydb.Open(ctx, smokeDBPath, nil)
	if err != nil {
		return fmt.Errorf("open db: %w", err)
