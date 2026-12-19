package admin

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLoginRateLimiterTryAcquireAtomic(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	limiter := newLoginRateLimiter(5, time.Minute, func() time.Time { return now })

	var allowed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if limiter.TryAcquire("10.0.0.1") {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	if allowed.Load() != 5 {
		t.Fatalf("concurrent attempts allowed = %d, want 5", allowed.Load())
	}
	if limiter.TryAcquire("10.0.0.1") {
		t.Fatal("attempt after limit must be rejected")
	}
	// Another IP is unaffected.
	if !limiter.TryAcquire("10.0.0.2") {
		t.Fatal("other IP must be allowed")
	}
	// After window expires attempts are allowed again.
	now = now.Add(time.Minute + time.Second)
	if !limiter.TryAcquire("10.0.0.1") {
		t.Fatal("attempt after window must be allowed")
	}
}

func TestLoginRateLimiterSweepsExpiredEntries(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	limiter := newLoginRateLimiter(5, time.Minute, func() time.Time { return now })
	for i := 0; i < 50; i++ {
		if !limiter.TryAcquire(fmt.Sprintf("10.0.1.%d", i)) {
			t.Fatalf("unexpected rejection for IP %d", i)
		}
	}
	limiter.mu.Lock()
	if len(limiter.failures) != 50 {
		limiter.mu.Unlock()
		t.Fatalf("expected 50 tracked IPs, got %d", len(limiter.failures))
	}
	limiter.mu.Unlock()

	now = now.Add(time.Minute + time.Second)
	if !limiter.TryAcquire("10.0.2.1") {
		t.Fatal("new IP must be allowed after window")
	}
	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	if _, exists := limiter.failures["10.0.1.0"]; exists {
		t.Fatal("expired IP entry must be swept")
	}
	if len(limiter.failures) != 1 {
		t.Fatalf("expected only new IP after sweep, got %d entries", len(limiter.failures))
	}
}

func TestLoginRateLimiterResetAfterSuccess(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	limiter := newLoginRateLimiter(5, time.Minute, func() time.Time { return now })
	for i := 0; i < 4; i++ {
		if !limiter.TryAcquire("10.0.0.1") {
			t.Fatalf("attempt %d should be allowed", i+1)
		}
	}
	if !limiter.TryAcquire("10.0.0.1") {
		t.Fatal("5th attempt should be allowed")
	}
	limiter.Reset("10.0.0.1")
	for i := 0; i < 5; i++ {
		if !limiter.TryAcquire("10.0.0.1") {
			t.Fatalf("attempt %d after reset should be allowed", i+1)
		}
	}
	if limiter.TryAcquire("10.0.0.1") {
		t.Fatal("attempt after limit must be rejected")
	}
}
