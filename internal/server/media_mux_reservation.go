package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// Only one mux slot can be active. The reservation is protected by the
// ordinary disk-write gate, including admission of each guarded write.
// It promises bytes against other cooperating writers, not the kernel.
type mediaMuxReservation struct {
	path    string
	root    string
	limit   int64
	minFree int64
	done    chan struct{}
}

var activeMediaMuxReservation *mediaMuxReservation

func reserveMediaMuxOutput(ctx context.Context, output string, maximum int64) (int64, func(), error) {
	unlock, err := acquireMediaDiskWrite(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer unlock()
	if activeMediaMuxReservation != nil {
		return 0, nil, errors.New("FFmpeg: конфликт резервирования диска")
	}
	if _, err := os.Lstat(output); !os.IsNotExist(err) {
		return 0, nil, errors.New("FFmpeg: временный выход уже существует или недоступен")
	}
	limit, err := mediaMuxOutputLimit(ctx, maximum)
	if err != nil {
		return 0, nil, err
	}
	root := filepath.Dir(output)
	var minFree int64
	if b, _ := ctx.Value(storageBudgetKey{}).(*storageBudget); b != nil {
		minFree = b.minFree
	}
	_, free, err := filesystemBytes(root)
	if err != nil {
		return 0, nil, errStorageBudgetProbe
	}
	limit = min(limit, free-minFree)
	if limit <= 0 {
		return 0, nil, errMediaMuxLimit
	}
	reservation := &mediaMuxReservation{path: output, root: root, limit: limit, minFree: minFree, done: make(chan struct{})}
	activeMediaMuxReservation = reservation
	var once sync.Once
	return limit, func() {
		once.Do(func() {
			// Even a canceled or failed subprocess must release its promise
			// after it is reaped. No caller context can prevent this cleanup.
			unlock, _ := acquireMediaDiskWrite(context.Background())
			defer unlock()
			activeMediaMuxReservation = nil
			close(reservation.done)
		})
	}, nil
}

// Use allocated physical blocks, not apparent length (which may be sparse).
// Read allocation before free space; a concurrent allocation can therefore
// only make this estimate more conservative. Unknown allocation is not
// credited. The output is private and only the muxer may modify it.
func (r *mediaMuxReservation) remaining() int64 {
	info, err := os.Lstat(r.path)
	if err != nil || !info.Mode().IsRegular() {
		return r.limit
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Blocks < 0 || stat.Blocks > (1<<63-1)/512 {
		return r.limit
	}
	return r.limit - min(r.limit, stat.Blocks*512)
}

// A waiting writer releases the disk gate before waiting. FFmpeg never
// needs this gate to write its output, so it can finish and wake everyone.
// The application assumes one data volume; a writer with quotas disabled
// still respects an active mux reservation.
func acquireMediaDiskWriteFor(ctx context.Context, size int64) (func(), error) {
	for {
		unlock, err := acquireMediaDiskWrite(ctx)
		if err != nil {
			return nil, err
		}
		r := activeMediaMuxReservation
		if r == nil || size == 0 {
			return unlock, nil
		}
		remaining := r.remaining()
		_, free, err := filesystemBytes(r.root)
		if err != nil {
			unlock()
			return nil, errStorageBudgetProbe
		}
		minFree := r.minFree
		if b, _ := ctx.Value(storageBudgetKey{}).(*storageBudget); b != nil {
			minFree = max(minFree, b.minFree)
		}
		if free >= minFree && free-minFree >= remaining && size <= free-minFree-remaining {
			return unlock, nil
		}
		done := r.done
		unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-done:
		}
	}
}
