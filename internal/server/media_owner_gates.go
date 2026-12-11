package server

import (
	"context"
	"crypto/sha256"
	"sync"
)

// Without a logical owner quota, independent archive stages can write
// concurrently. Quota snapshots and rendition jobs still take the entire
// owner gate. A fixed shard set bounds memory, and the admission gate prevents
// new readers from starving an exclusive acquisition.
const ownerArchiveSlots = 4

type mediaOwnerGate struct {
	once      sync.Once
	admission chan struct{}
	busy      chan struct{}
}

type mediaOwnerGates struct {
	shards [64]mediaOwnerGate
}

func (g *mediaOwnerGates) gate(owner string) *mediaOwnerGate {
	hash := sha256.Sum256([]byte(owner))
	return &g.shards[int(hash[0])%len(g.shards)]
}

func (g *mediaOwnerGates) acquire(ctx context.Context, owner string) (func(), error) {
	return g.acquireSlots(ctx, owner, ownerArchiveSlots)
}

func (g *mediaOwnerGates) acquireShared(ctx context.Context, owner string) (func(), error) {
	return g.acquireSlots(ctx, owner, 1)
}

func (g *mediaOwnerGates) acquireSlots(ctx context.Context, owner string, slots int) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	shard := g.gate(owner)
	shard.once.Do(func() {
		shard.admission = make(chan struct{}, 1)
		shard.busy = make(chan struct{}, ownerArchiveSlots)
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case shard.admission <- struct{}{}:
	}
	defer func() { <-shard.admission }()
	acquired := 0
	release := func() {
		for i := 0; i < acquired; i++ {
			<-shard.busy
		}
	}
	for acquired < slots {
		select {
		case <-ctx.Done():
			release()
			return nil, ctx.Err()
		case shard.busy <- struct{}{}:
			acquired++
		}
	}
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	var once sync.Once
	return func() { once.Do(release) }, nil
}

// FFmpeg's output is already on disk. Validate the actual logical quota
// and remaining physical reserve before handing it to the publication
// transaction, rather than subtracting its size from free space twice.
func checkVideoRenditionBudget(ctx context.Context, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b, _ := ctx.Value(storageBudgetKey{}).(*storageBudget)
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return checkCompletedMediaOutputLocked(b, size)
}
