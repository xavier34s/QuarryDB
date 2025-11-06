package btree

import (
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Crash-recovery corruption with savepoint-stress workload
// (zero-content overflow pages).
//
// STABLE EXTERNAL REPRO (100% reliable, requires the crash test harness
// in quarrydb-tests/crashtest/):
//
//   go test -v -timeout 60s -run TestCrashFuzz ./crashtest/ \
//     -crash.iterations=20 -crash.workload=savepoint-stress \
//     -crash.flush-mode=random -crash.seed=55443322
//
// This consistently fails within the first 20 iterations with errors like:
//   - btree: invalid page number (child/overflow pointer is 0)
//   - expected present but not found (committed keys missing)
//
// The in-process tests below exercise the same savepoint patterns but use
// rawClose instead of SIGKILL, which doesn't reproduce the exact same
// corruption because it can't interrupt mid-I/O operations (WriteAt, fdatasync).

// TestSavepointCrashRecovery exercises nested savepoints with concurrent
// readers and checkpoints, then simulates crash via rawClose at various
// points. Tests WAL recovery correctness after savepoint-style operations.
func TestSavepointCrashRecovery(t *testing.T) {
	seeds := []int64{42, 12345, 55443322, 88776655, 99887766}

	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "test.db")

			rng := rand.New(rand.NewSource(seed))

			numCycles := 50
			for cycle := 0; cycle < numCycles; cycle++ {
				runSavepointCrashCycle(t, path, rng, cycle)
			}

			db := openDBNoCleanup(t, path)
			defer func() { _ = db.Close() }()
			verifyDBIntegrity(t, db)
		})
	}
}

// TestSavepointCrashPartialCheckpoint simulates a crash during checkpoint
// by doing savepoint work, starting a checkpoint (writing WAL frames to DB),
// then truncating the DB file to simulate a partial write.
func TestSavepointCrashPartialCheckpoint(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	walPath := path + "-wal"

	rng := rand.New(rand.NewSource(42))

	for cycle := 0; cycle < 30; cycle++ {
		db := openDBNoCleanup(t, path)

		nsName := "docs"
		func() {
			tx, err := db.BeginWrite()
			if err != nil {
				return
			}
			_, _ = tx.CreateNamespace(nsName)
			_ = tx.Commit()
		}()

		ns, err := db.getNamespaceLocked(nsName)
		if err != nil {
			rawClose(db)
			continue
		}

		// Do savepoint work
		for i := 0; i < 3+rng.Intn(5); i++ {
			tx, err := db.BeginWrite()
			if err != nil {
				break
			}

			for j := 0; j < 1+rng.Intn(10); j++ {
				key := fmt.Sprintf("key-%06d", rng.Intn(500))
				val := make([]byte, 10+rng.Intn(200))
				rng.Read(val)
				_ = tx.Put(ns, []byte(key), val)
			}

			spId, spErr := tx.Savepoint()
			if spErr != nil {
				_ = tx.Rollback()
				continue
			}

			for j := 0; j < 1+rng.Intn(10); j++ {
				key := fmt.Sprintf("key-%06d", rng.Intn(500))
				val := make([]byte, 10+rng.Intn(200))
				rng.Read(val)
				_ = tx.Put(ns, []byte(key), val)
			}

			if rng.Float64() < 0.3 {
				_ = tx.RollbackToSavepoint(spId)
			} else {
				_ = tx.ReleaseSavepoint(spId)
			}

			_ = tx.Commit()
		}

		// Do a full checkpoint to write WAL pages to DB
		_ = db.Checkpoint(CheckpointFull)

		// Do more savepoint work (creates new WAL frames after checkpoint)
		for i := 0; i < 2+rng.Intn(3); i++ {
			tx, err := db.BeginWrite()
			if err != nil {
				break
			}
			for j := 0; j < 1+rng.Intn(10); j++ {
				key := fmt.Sprintf("key-%06d", rng.Intn(500))
				val := make([]byte, 10+rng.Intn(200))
				rng.Read(val)
				_ = tx.Put(ns, []byte(key), val)
			}
			spId, _ := tx.Savepoint()
			for j := 0; j < 1+rng.Intn(5); j++ {
				key := fmt.Sprintf("key-%06d", rng.Intn(500))
				_ = tx.Delete(ns, []byte(key))
			}
			if rng.Float64() < 0.4 {
				_ = tx.RollbackToSavepoint(spId)
			} else {
				_ = tx.ReleaseSavepoint(spId)
			}
			_ = tx.Commit()
		}

		// rawClose — WAL has committed frames not yet checkpointed
		rawClose(db)

		// Simulate partial checkpoint corruption: truncate the DB file
		// to somewhere between its pre-checkpoint and post-checkpoint size.
		// This mimics SIGKILL during a checkpoint where some pages were
		// written to the DB file but not all.
		if rng.Float64() < 0.3 {
			dbInfo, err := os.Stat(path)
			if err == nil && dbInfo.Size() > int64(DefaultPageSize) {
				// Truncate to a random page boundary within the file
				numPages := dbInfo.Size() / int64(DefaultPageSize)
				if numPages > 2 {
					truncPages := 2 + rng.Int63n(numPages-1)
					truncSize := truncPages * int64(DefaultPageSize)
					if truncSize < dbInfo.Size() {
						_ = os.Truncate(path, truncSize)
					}
				}
			}
		}

		// Simulate partial WAL truncation (SIGKILL during WAL write)
		if rng.Float64() < 0.2 {
			walInfo, err := os.Stat(walPath)
			if err == nil && walInfo.Size() > int64(walHeaderSize) {
				frameSize := int64(walFrameSize) + int64(DefaultPageSize)
				// Truncate mid-frame
				truncAt := walInfo.Size() - rng.Int63n(frameSize)
				if truncAt > int64(walHeaderSize) {
					_ = os.Truncate(walPath, truncAt)
				}
			}
		}
	}

	// Final verification
	db := openDBNoCleanup(t, path)
	defer func() { _ = db.Close() }()
	verifyDBIntegrity(t, db)
}

// TestSavepointCrashConcurrentReadersCheckpoint is a high-concurrency variant
// that runs readers and checkpoints concurrently with savepoint operations,
// then crashes.
func TestSavepointCrashConcurrentReadersCheckpoint(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	rng := rand.New(rand.NewSource(31337))

	for cycle := 0; cycle < 40; cycle++ {
		runSavepointCrashCycleConcurrent(t, path, rng, cycle)
	}

	db := openDBNoCleanup(t, path)
	defer func() { _ = db.Close() }()
	verifyDBIntegrity(t, db)
}

// TestSavepointCrashHeavyFreelist combines savepoint operations with heavy
// insert/delete cycles that stress the freelist, then crashes mid-operation.
func TestSavepointCrashHeavyFreelist(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	rng := rand.New(rand.NewSource(99887766))

	for cycle := 0; cycle < 30; cycle++ {
