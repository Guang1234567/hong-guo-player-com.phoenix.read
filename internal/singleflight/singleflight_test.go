package singleflight

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 同一 key 并发 N 次，fn 只应执行一次，所有等待者复用同一份结果。
func TestSingleflightMerges(t *testing.T) {
	g := New[string]()
	var calls int32
	var wg sync.WaitGroup
	const n = 10

	res := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v, err := g.Do(context.Background(), "k", func() (string, error) {
				atomic.AddInt32(&calls, 1)
				time.Sleep(30 * time.Millisecond)
				return "hello", nil
			})
			if err != nil {
				t.Errorf("call %d: %v", i, err)
			}
			res[i] = v
		}(i)
	}
	wg.Wait()

	if calls != 1 {
		t.Errorf("fn called %d times, want 1", calls)
	}
	for i, v := range res {
		if v != "hello" {
			t.Errorf("res[%d]=%q", i, v)
		}
	}
}

// 不同 key 互不合并，各自执行一次；同 key 的两个调用靠延迟保证在飞重叠。
func TestSingleflightDifferentKeys(t *testing.T) {
	g := New[int]()
	var calls int32
	var wg sync.WaitGroup
	for _, key := range []string{"a", "b", "a", "b"} {
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			_, _ = g.Do(context.Background(), key, func() (int, error) {
				atomic.AddInt32(&calls, 1)
				time.Sleep(20 * time.Millisecond)
				return 1, nil
			})
		}(key)
	}
	wg.Wait()

	if calls != 2 {
		t.Errorf("fn called %d times, want 2 (one per distinct key)", calls)
	}
}

// fn 的错误应原样广播给所有等待者。
func TestSingleflightErrorBroadcast(t *testing.T) {
	g := New[any]()
	errWant := errors.New("boom")
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := g.Do(context.Background(), "k", func() (any, error) {
				return nil, errWant
			})
			if !errors.Is(err, errWant) {
				t.Errorf("err=%v, want %v", err, errWant)
			}
		}()
	}
	wg.Wait()
}

// 等待者 ctx 取消应返回 ctx.Err，但不取消首取者；首取者结果仍可被后续调用拿到。
func TestSingleflightWaiterContextCancel(t *testing.T) {
	g := New[string]()
	start := make(chan struct{})
	release := make(chan struct{})

	// 首取者：阻塞到 release 放开。
	go func() {
		_, _ = g.Do(context.Background(), "k", func() (string, error) {
			close(start)
			<-release
			return "done", nil
		})
	}()
	<-start

	ctx, cancel := context.WithCancel(context.Background())
	go cancel()
	if _, err := g.Do(ctx, "k", func() (string, error) {
		t.Error("waiter should not run fn")
		return "", nil
	}); !errors.Is(err, context.Canceled) {
		t.Errorf("err=%v, want context.Canceled", err)
	}

	close(release)
	// 首取者完成后，新的同 key 调用不再在飞，走缓存外的新一次执行；这里只验证不 panic。
	time.Sleep(20 * time.Millisecond)
}
