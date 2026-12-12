package server

import (
	"context"
	"sync"
	"time"
)

const mediaRateChunk = 32 * 1024

func validDownloadRate(rate int) bool {
	return rate == 0 || (rate >= 64 && rate <= 1048576)
}

func (a *Accounts) downloadRateLocked() int {
	if a.data.DownloadRateKiB != nil && validDownloadRate(*a.data.DownloadRateKiB) {
		return *a.data.DownloadRateKiB
	}
	return 0
}

func (a *Accounts) downloadRate() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.downloadRateLocked()
}

// A single bucket bounds aggregate application reads across archive workers
// and segment workers. No future reservation is made: cancellation cannot
// leave artificial bandwidth debt for unrelated transfers.
type mediaRateLimiter struct {
	mu     sync.Mutex
	last   time.Time
	rate   int
	tokens float64
}

func (l *mediaRateLimiter) wait(ctx context.Context, n int, currentRate func() int) error {
	if n <= 0 {
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		l.mu.Lock()
		now := time.Now()
		rate := currentRate()
		if rate != l.rate || l.last.IsZero() {
			l.rate, l.last, l.tokens = rate, now, 0
		}
		if rate == 0 {
			l.mu.Unlock()
			return nil
		}
		perSecond := float64(rate) * 1024
		capacity := float64(max(mediaRateChunk*2, n))
		l.tokens = min(capacity, l.tokens+now.Sub(l.last).Seconds()*perSecond)
		l.last = now
		if l.tokens >= float64(n) {
			l.tokens -= float64(n)
			l.mu.Unlock()
			return nil
		}
		delay := time.Duration((float64(n)-l.tokens)/perSecond*float64(time.Second)) + time.Millisecond
		l.mu.Unlock()
		timer := time.NewTimer(min(delay, 100*time.Millisecond))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
