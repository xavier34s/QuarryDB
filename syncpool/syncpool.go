package syncpool

import (
	"sync"
	"unsafe"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

func NewSyncPool(sizeLimit int) *SyncPool {
	return &SyncPool{
		sizeLimit: sizeLimit,
		pool: &sync.Pool{
			New: func() any {
				return &DocBuffer{
					Arena:  &anyenc.Arena{},
					Parser: &anyenc.Parser{},
				}
			},
		},
	}
}

type SyncPool struct {
	pool      *sync.Pool
	sizeLimit int
}

type DocBuffer struct {
	SmallBuf   []byte
	DocBuf     []byte
	ScratchBuf []byte
	// Leaves is the scratch for path resolution through arrays (query.Key).
	Leaves []anyenc.Leaf
	Arena  *anyenc.Arena
	Parser *anyenc.Parser
}

func (sp *SyncPool) GetDocBuf() *DocBuffer {
	buf := sp.pool.Get().(*DocBuffer)
	if buf == nil {
		buf = &DocBuffer{
			Arena:  &anyenc.Arena{},
			Parser: &anyenc.Parser{},
		}
	}
