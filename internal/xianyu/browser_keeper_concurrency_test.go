package xianyu

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBrowserKeeper_GlobalConcurrencySemaphore(t *testing.T) {
	// 1. Default maxConcurrent is 2
	bkDefault := NewBrowserKeeper(BrowserKeeperConfig{ProfileRoot: t.TempDir()})
	defer bkDefault.Close()
	if bkDefault.maxConcurrent != 2 {
		t.Fatalf("expected default maxConcurrent=2, got %d", bkDefault.maxConcurrent)
	}

	// 2. Env BROWSER_MAX_CONCURRENT override
	t.Setenv("BROWSER_MAX_CONCURRENT", "3")
	bkEnv := NewBrowserKeeper(BrowserKeeperConfig{ProfileRoot: t.TempDir()})
	defer bkEnv.Close()
	if bkEnv.maxConcurrent != 3 {
		t.Fatalf("expected env maxConcurrent=3, got %d", bkEnv.maxConcurrent)
	}

	// 3. Explicit MaxConcurrent=2 strictly caps concurrent launches
	bk := NewBrowserKeeper(BrowserKeeperConfig{
		ProfileRoot:   t.TempDir(),
		MaxConcurrent: 2,
	})
	defer bk.Close()

	var active atomic.Int32
	var maxObserved atomic.Int32
	bk.launchFn = func(ctx context.Context, accountDBID int64, profileDir string) (*browserProcess, error) {
		cur := active.Add(1)
		for {
			prev := maxObserved.Load()
			if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
				break
			}
		}
		return &browserProcess{
			closeFn: func() {
				active.Add(-1)
			},
		}, nil
	}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		id := int64(i + 1)
		go func() {
			defer wg.Done()
			proc, err := bk.launchWithSlot(context.Background(), id, t.TempDir())
			if err != nil {
				t.Errorf("launchWithSlot(%d) failed: %v", id, err)
				return
			}
			time.Sleep(30 * time.Millisecond)
			proc.close()
		}()
	}
	wg.Wait()

	if maxObserved.Load() > 2 {
		t.Fatalf("concurrency cap violated: maxObserved=%d > 2", maxObserved.Load())
	}
	if active.Load() != 0 {
		t.Fatalf("expected all processes closed, active=%d", active.Load())
	}

	// 4. Launch error releases slot immediately
	bk.launchFn = func(ctx context.Context, accountDBID int64, profileDir string) (*browserProcess, error) {
		return nil, errors.New("boom")
	}
	for i := 0; i < 5; i++ {
		if _, err := bk.launchWithSlot(context.Background(), int64(i), t.TempDir()); err == nil {
			t.Fatalf("expected launch error")
		}
	}

	// 5. Blocked slot respects ctx deadline
	bk.launchFn = func(ctx context.Context, accountDBID int64, profileDir string) (*browserProcess, error) {
		return &browserProcess{}, nil
	}
	p1, err := bk.launchWithSlot(context.Background(), 1, t.TempDir())
	if err != nil {
		t.Fatalf("p1: %v", err)
	}
	defer p1.close()
	p2, err := bk.launchWithSlot(context.Background(), 2, t.TempDir())
	if err != nil {
		t.Fatalf("p2: %v", err)
	}
	defer p2.close()

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, err := bk.launchWithSlot(ctx, 3, t.TempDir()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded when slots full, got %v", err)
	}
}
