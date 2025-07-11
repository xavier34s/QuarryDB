package durability

import (
	"context"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

type Options struct {
	AutoFlushEnable    bool
	AutoFlushIdleAfter time.Duration
	AutoFlushFunc      func(ctx context.Context, db *btree.DB) error

	// AcquireWrite acquires write access to the database
	AcquireWrite func(ctx context.Context, fn func(db *btree.DB) error) error
	Sentinel     Sentinel
	Logger       *log.Logger
}

type Sentinel interface {
	OnOpen(ctx context.Context) (dirty bool, err error)
	MarkDirty()
	MarkClean()
}

type Controller struct {
	opts            Options
	timer           *time.Timer
	timerMu         sync.Mutex
	running         atomic.Bool
	autoFlushCtx    context.Context
	autoFlushCancel context.CancelFunc
	autoFlushWG     sync.WaitGroup
	lastWriteTime   atomic.Int64
}

func NewController(opts Options) *Controller {
	if opts.AutoFlushIdleAfter <= 0 {
		opts.AutoFlushIdleAfter = 20 * time.Second
	}

	if opts.AutoFlushFunc == nil {
		flush, _ := NewFlushFunc(FlushModeCheckpointPassive)
		opts.AutoFlushFunc = flush
	}

	c := &Controller{
		opts: opts,
	}
	if opts.AutoFlushEnable {
		c.timer = time.NewTimer(opts.AutoFlushIdleAfter)
		if !c.timer.Stop() {
			<-c.timer.C
		}
	}

	return c
}

func (c *Controller) OnOpen(ctx context.Context) (dirty bool, err error) {
	if c.opts.Sentinel != nil {
		dirty, err = c.opts.Sentinel.OnOpen(ctx)
	}

	return dirty, nil
}

// MarkCleanAfterCheck marks the DB as clean after a successful integrity check.
func (c *Controller) MarkCleanAfterCheck() {
	if c.opts.Sentinel != nil {
		c.opts.Sentinel.MarkClean()
	}
}

// Start runs the idle-flush loop. Only Stop (db.Close) ends it: the
// loop is not tied to the opener's context, which is typically
