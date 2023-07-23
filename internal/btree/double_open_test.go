//go:build (linux || darwin) && (amd64 || arm64)

package btree

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testDMSProbeEnv          = "TEST_SHM_DMS_PROBE_PATH"
	testRefusedOpenReaderEnv = "TEST_REFUSED_OPEN_READER_DIR"
)

// shmProbe is what ANOTHER process sees of the live handle's shm: the
// lock type on the DMS byte (F_RDLCK while a live attacher holds it,
// F_UNLCK once nobody does) and the wal-index header plus checkpoint
// info (region 0, first 136 bytes). Same-process probes always report
// F_UNLCK, and opening the shm in-process drops the live handle's record
// locks, hence the child.
type shmProbe struct {
	dms    string
	size   int
	header []byte
}

func (p shmProbe) String() string {
	u := func(off int) uint32 { return binary.LittleEndian.Uint32(p.header[off:]) }
	return fmt.Sprintf("dms=%s size=%d mxFrame=%d nBackfill=%d aReadMark=[%d %d %d %d %d] nBackfillAttempted=%d",
		p.dms, p.size, u(16), u(96), u(100), u(104), u(108), u(112), u(116), u(128))
}

func probeShmFromChild(t *testing.T, shmPath string) shmProbe {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestMmap_RefusedSameProcessOpenLeavesLiveShmIntact$", "-test.v")
	cmd.Env = append(os.Environ(), testDMSProbeEnv+"="+shmPath)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	var p shmProbe
	for _, line := range strings.Split(string(out), "\n") {
		switch {
		case strings.HasPrefix(line, "DMS="):
			p.dms = strings.TrimSpace(strings.TrimPrefix(line, "DMS="))
		case strings.HasPrefix(line, "SIZE="):
			_, err = fmt.Sscanf(line, "SIZE=%d", &p.size)
			require.NoError(t, err)
		case strings.HasPrefix(line, "HDR="):
			p.header, err = hex.DecodeString(strings.TrimSpace(strings.TrimPrefix(line, "HDR=")))
			require.NoError(t, err)
		}
	}
	require.NotEmpty(t, p.dms, "no DMS line in child output:\n%s", out)
	require.Len(t, p.header, 136)
	return p
}

func shmProbeChild(t *testing.T, shmPath string) {
	f, err := os.OpenFile(shmPath, os.O_RDWR, 0)
	require.NoError(t, err)
	defer f.Close()
	fl := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0, Start: shmDMSOffset, Len: 1}
	require.Zero(t, fcntlFlock(f.Fd(), syscall.F_GETLK, &fl))
	name := map[int16]string{syscall.F_RDLCK: "F_RDLCK", syscall.F_WRLCK: "F_WRLCK", syscall.F_UNLCK: "F_UNLCK"}[fl.Type]
	raw, err := os.ReadFile(shmPath)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(raw), 136)
	fmt.Printf("DMS=%s\nSIZE=%d\nHDR=%s\n", name, len(raw), hex.EncodeToString(raw[:136]))
}

// A second Open of a DB this process already holds is refused before it
// takes a lock or opens the WAL and shm, so the live handle sees nothing
// of it: its wal-index header, its DMS attachment and its readers'
// snapshots stay as they were. A same-process attacher would win the DMS
// election (record locks are per process), truncate the live shm and, on
// closing its fd, drop every record lock the process holds on it.
func TestMmap_RefusedSameProcessOpenLeavesLiveShmIntact(t *testing.T) {
	if shmPath := os.Getenv(testDMSProbeEnv); shmPath != "" {
		shmProbeChild(t, shmPath)
		return
	}
	path := filepath.Join(t.TempDir(), "live.db")
	db, err := testOpen(t, path, Options{DisableAutoCheckpoint: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	shmPath := path + "-wal-shm"
