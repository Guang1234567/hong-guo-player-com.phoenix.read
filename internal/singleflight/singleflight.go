// Package singleflight 按 key 合并并发执行：同一时刻只有首个调用者运行 fn，
// 其余并发调用者等待并复用同一份结果，避免对同一资源重复回源 / 重复计算。
//
// 本包不依赖任何项目内代码或第三方库，可把整个目录拷贝到其他 Go 项目直接复用。
//
// 典型用法：
//
//	group := singleflight.New[[]byte]()
//	val, err := group.Do(ctx, "cache-key", func() ([]byte, error) {
//	    return fetchFromRemote()
//	})
package singleflight

import (
	"context"
	"sync"
)

// Group 按 key 去重的并发执行组，结果类型由泛型 T 指定。
// 零值不可用，请用 New 构造。
type Group[T any] struct {
	mu sync.Mutex
	m  map[string]*call[T]
}

// call 记录一次在飞调用的完成通道与结果。
type call[T any] struct {
	done chan struct{}
	val  T
	err  error
}

// New 构造一个空的单飞组。
func New[T any]() *Group[T] {
	return &Group[T]{m: make(map[string]*call[T])}
}

// Do 按 key 执行或等待：
//   - 若已有同 key 的调用在飞，等待其完成并复用结果，不会再次运行 fn；
//   - 否则由当前调用者运行一次 fn，结果广播给后续同 key 的等待者。
//
// ctx 只用于等待结果时的取消；fn 自身的超时 / 取消由 fn 内部按需处理。
// fn 只在首取者协程运行一次，其返回的 err 会原样分发给所有等待者。
func (g *Group[T]) Do(ctx context.Context, key string, fn func() (T, error)) (T, error) {
	g.mu.Lock()
	if c, ok := g.m[key]; ok {
		g.mu.Unlock()
		return g.wait(ctx, c)
	}
	c := &call[T]{done: make(chan struct{})}
	g.m[key] = c
	g.mu.Unlock()

	go func() {
		c.val, c.err = fn()
		close(c.done)
		g.mu.Lock()
		delete(g.m, key)
		g.mu.Unlock()
	}()

	return g.wait(ctx, c)
}

// wait 阻塞至在飞调用完成，或 ctx 取消。
func (g *Group[T]) wait(ctx context.Context, c *call[T]) (T, error) {
	select {
	case <-c.done:
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
	return c.val, c.err
}
