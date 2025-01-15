package btree

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFreelistAllocFree(t *testing.T) {
	p := tempPager(t)

	// Allocate some pages
	pages := make([]uint32, 5)
	for i := range pages {
		pg, err := p.allocatePage()
		require.NoError(t, err)
		pages[i] = pg.pgno
		p.releasePage(pg)
	}

	// Free them
	for _, pgno := range pages {
		require.NoError(t, p.freePage(pgno))
	}

	assert.Equal(t, uint32(5), p.header.TotalFreelistPgs)
	assert.NotEqual(t, uint32(0), p.header.FirstFreelistPg)

	// Reallocate - should reuse freed pages
	dbSizeBefore := p.dbSize.Load()
	reused := make([]uint32, 5)
	for i := range reused {
		pg, err := p.allocatePage()
		require.NoError(t, err)
		reused[i] = pg.pgno
		p.releasePage(pg)
	}

	// DB should not have grown
	assert.Equal(t, dbSizeBefore, p.dbSize.Load())
	assert.Equal(t, uint32(0), p.header.TotalFreelistPgs)
	assert.Equal(t, uint32(0), p.header.FirstFreelistPg)
}

func TestFreelistTrunkOverflow(t *testing.T) {
	p := tempPager(t)
	maxLeaves := p.freelistMaxLeaves() // 1022 for 4KB pages

	// Allocate enough pages to fill one trunk and overflow
	total := maxLeaves + 5
	pages := make([]uint32, total)
	for i := range pages {
		pg, err := p.allocatePage()
		require.NoError(t, err)
		pages[i] = pg.pgno
		p.releasePage(pg)
	}

	// Free all
	for _, pgno := range pages {
		require.NoError(t, p.freePage(pgno))
	}
