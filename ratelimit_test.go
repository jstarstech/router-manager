package main

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestRateLimiterWriteBurstAndRefill(t *testing.T) {
	limiter := newRateLimiter()
	now := time.Unix(1000, 0)
	limiter.now = func() time.Time { return now }

	for i := 0; i < rateLimitWriteBurst; i++ {
		if _, ok := limiter.allow("192.168.88.50", true); !ok {
			t.Fatalf("write %d within burst was denied", i)
		}
	}
	retryAfter, ok := limiter.allow("192.168.88.50", true)
	if ok {
		t.Fatal("expected write burst to be limited")
	}
	if retryAfter < time.Second {
		t.Errorf("retryAfter = %v, want at least 1s", retryAfter)
	}
	if _, ok := limiter.allow("192.168.88.51", true); !ok {
		t.Error("a different IP should have its own bucket")
	}

	now = now.Add(2 * time.Second)
	if _, ok := limiter.allow("192.168.88.50", true); !ok {
		t.Error("expected one token to refill after 2s")
	}
	if _, ok := limiter.allow("192.168.88.50", true); ok {
		t.Error("expected only one token to refill after 2s")
	}
}

func TestRateLimiterReadAndWriteBucketsAreSeparate(t *testing.T) {
	limiter := newRateLimiter()
	now := time.Unix(1000, 0)
	limiter.now = func() time.Time { return now }

	for i := 0; i < rateLimitWriteBurst; i++ {
		limiter.allow("192.168.88.50", true)
	}
	if _, ok := limiter.allow("192.168.88.50", true); ok {
		t.Fatal("expected writes to be exhausted")
	}
	if _, ok := limiter.allow("192.168.88.50", false); !ok {
		t.Error("exhausting writes must not consume read tokens")
	}

	for i := 0; i < rateLimitReadBurst; i++ {
		if _, ok := limiter.allow("10.0.0.1", false); !ok {
			t.Fatalf("read %d within burst was denied", i)
		}
	}
	if _, ok := limiter.allow("10.0.0.1", false); ok {
		t.Error("expected read burst to be limited")
	}
}

func TestRateLimitMiddlewareReturns429(t *testing.T) {
	limiter := newRateLimiter()
	limiter.now = func() time.Time { return time.Unix(1000, 0) }
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := withRateLimit(next, limiter, Config{})

	for i := 0; i < rateLimitWriteBurst; i++ {
		rr := doRequest(handler, http.MethodPost, "/api/port-mapping", `{}`)
		if rr.Code != http.StatusOK {
			t.Fatalf("write %d got %d, want 200", i, rr.Code)
		}
	}

	rr := doRequest(handler, http.MethodPost, "/api/port-mapping", `{}`)
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("got %d, want 429", rr.Code)
	}
	if rr.Header().Get("Retry-After") == "" {
		t.Error("expected Retry-After header on 429")
	}

	static := doRequest(handler, http.MethodGet, "/assets/index.js", "")
	if static.Code != http.StatusOK {
		t.Errorf("static path got %d, want 200 (not rate limited)", static.Code)
	}
}

func TestCommandSlotsLimit(t *testing.T) {
	manager := NewRouterManager(Config{}, nil)
	ctx := context.Background()

	for i := 0; i < maxConcurrentCommands; i++ {
		if err := manager.acquireCommandSlot(ctx); err != nil {
			t.Fatalf("slot %d: %v", i, err)
		}
	}

	waitCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := manager.acquireCommandSlot(waitCtx); err == nil {
		t.Fatal("expected acquiring a slot beyond the cap to wait until ctx expires")
	}

	manager.releaseCommandSlot()
	okCtx, okCancel := context.WithTimeout(ctx, time.Second)
	defer okCancel()
	if err := manager.acquireCommandSlot(okCtx); err != nil {
		t.Fatalf("expected a free slot after release: %v", err)
	}
}
