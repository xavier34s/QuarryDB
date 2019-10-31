package main

import (
	"context"
	"sync"
)

var mainCtx = &contextKeeper{}

func init() {
	mainCtx.CancelAndReplace()
}

type contextKeeper struct {
	mu     sync.Mutex
