package parallel

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 全部成功：Wait 返回 nil，每个任务都执行到。
func TestGroupAllSuccess(t *testing.T) {
	var g Group
	var ran int32
	for i := 0; i < 8; i++ {
		g.Go(func() error {
			atomic.AddInt32(&ran, 1)
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		t.Errorf("Wait=%v, want nil", err)
	}
	if ran != 8 {
		t.Errorf("ran=%d, want 8", ran)
	}
}

// 部分失败：Wait 返回非 nil，未出错的任务仍跑完。
func TestGroupFirstError(t *testing.T) {
	var g Group
	var okRan int32
	errWant := errors.New("boom")
	for i := 0; i < 6; i++ {
		i := i
		g.Go(func() error {
			if i == 2 {
				return errWant
			}
			atomic.AddInt32(&okRan, 1)
			return nil
		})
	}
	err := g.Wait()
	if !errors.Is(err, errWant) {
		t.Errorf("Wait=%v, want %v", err, errWant)
	}
	if okRan != 5 {
		t.Errorf("okRan=%d, want 5", okRan)
	}
}

// 首个任务出错后，WithContext 派生的 ctx 被取消，其余任务可感知退出。
func TestGroupContextCancel(t *testing.T) {
	g, ctx := WithContext(context.Background())
	started := make(chan struct{})
	boom := errors.New("boom")

	g.Go(func() error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	g.Go(func() error {
		<-started
		return boom
	})

	if err := g.Wait(); !errors.Is(err, boom) {
		t.Errorf("Wait=%v, want boom", err)
	}
	if ctx.Err() == nil {
		t.Error("derived ctx should be canceled after first error")
	}
}

// SetLimit 限制本组同时活跃的 goroutine 数。
func TestGroupSetLimit(t *testing.T) {
	g := Group{}
	g.SetLimit(2)
	var inFlight int32
	var peak int32
	var mu sync.Mutex

	for i := 0; i < 6; i++ {
		g.Go(func() error {
			cur := atomic.AddInt32(&inFlight, 1)
			mu.Lock()
			if cur > peak {
				peak = cur
			}
			mu.Unlock()
			time.Sleep(20 * time.Millisecond)
			atomic.AddInt32(&inFlight, -1)
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	if peak > 2 {
		t.Errorf("peak in-flight=%d, want <=2", peak)
	}
}

// 信号量并发上限：临界区内同时在飞的数量不超过容量。
func TestSemaphoreLimit(t *testing.T) {
	sem := NewSemaphore(2)
	var inFlight int32
	var peak int32
	var mu sync.Mutex
	var wg sync.WaitGroup

	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = sem.Run(context.Background(), func() error {
				cur := atomic.AddInt32(&inFlight, 1)
				mu.Lock()
				if cur > peak {
					peak = cur
				}
				mu.Unlock()
				time.Sleep(20 * time.Millisecond)
				atomic.AddInt32(&inFlight, -1)
				return nil
			})
		}()
	}
	wg.Wait()

	if peak > 2 {
		t.Errorf("peak in-flight=%d, want <=2", peak)
	}
}

// Run 结束后自动归还名额，后续调用可再次获取。
func TestSemaphoreRunReleases(t *testing.T) {
	sem := NewSemaphore(1)
	for i := 0; i < 3; i++ {
		if err := sem.Run(context.Background(), func() error { return nil }); err != nil {
			t.Fatalf("Run %d: %v", i, err)
		}
	}
}

// 名额被占满时，等待中的 Acquire 在 ctx 取消后返回 ctx.Err()，不占用名额。
func TestSemaphoreContextCancel(t *testing.T) {
	sem := NewSemaphore(1)
	if err := sem.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go cancel()
	if err := sem.Acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("err=%v, want context.Canceled", err)
	}
	sem.Release()
}
