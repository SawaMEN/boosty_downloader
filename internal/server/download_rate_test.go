package server

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestSharedMediaRateLimiter(t *testing.T) {
	var limiter mediaRateLimiter
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := limiter.wait(ctx, mediaRateChunk, func() int { return 64 }); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if elapsed := time.Since(start); elapsed < 950*time.Millisecond {
		t.Fatalf("parallel reads bypassed aggregate limit: %s", elapsed)
	}
	stopped, stop := context.WithCancel(context.Background())
	stop()
	if err := limiter.wait(stopped, mediaRateChunk, func() int { return 64 }); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
	if err := limiter.wait(ctx, mediaRateChunk, func() int { return 0 }); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadRateValidation(t *testing.T) {
	for _, value := range []int{0, 64, 1024, 1048576} {
		if !validDownloadRate(value) {
			t.Fatalf("valid rate rejected: %d", value)
		}
	}
	for _, value := range []int{-1, 1, 63, 1048577} {
		if validDownloadRate(value) {
			t.Fatalf("invalid rate accepted: %d", value)
		}
	}
}
