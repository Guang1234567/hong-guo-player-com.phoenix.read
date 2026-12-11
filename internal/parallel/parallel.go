// Package parallel 提供两组并发原语：
//
//   - Group：一组任务并发执行、等齐并汇聚首个错误，API 对齐 errgroup；
//   - Semaphore：独立的并发名额限流，保护跨批次的共享资源。
//
// Group 的设计灵感来自官方 golang.org/x/sync/errgroup，这里去掉外部依赖、
// 只保留本项目用到的能力，可把整个目录拷贝到其他 Go 项目复用。
package parallel

import (
	"context"
	"sync"
)

// Group 并发执行一组任务，行为与 API 对齐 errgroup：
//
//   - Go 提交一个任务；Wait 阻塞至全部结束并返回首个非 nil 错误。
//   - WithContext 派生可取消 ctx；首个任务出错会取消其余在飞任务。
//   - SetLimit 限制本组同时活跃的 goroutine 数。
//
// Group 面向同一批一次性任务，不要复用到不同任务上。零值即可用（无取消、无上限）。
type Group struct {
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	sem     chan struct{}
	errOnce sync.Once
	err     error
}

// WithContext 返回一个 Group 与派生 ctx；首个任务出错、或 Wait 结束时取消该 ctx。
func WithContext(ctx context.Context) (*Group, context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	return &Group{cancel: cancel}, ctx
}

// Go 在新 goroutine 中提交任务；达到 SetLimit 上限时阻塞，直到有槽位释放。
func (g *Group) Go(f func() error) {
	if g.sem != nil {
		g.sem <- struct{}{}
	}
	g.wg.Add(1)
	go func() {
		defer g.done()
		if err := f(); err != nil {
			g.errOnce.Do(func() {
				g.err = err
				if g.cancel != nil {
					g.cancel()
				}
			})
		}
	}()
}

// done 释放名额并登记任务结束。
func (g *Group) done() {
	if g.sem != nil {
		<-g.sem
	}
	g.wg.Done()
}

// Wait 阻塞至所有任务结束，返回首个非 nil 错误；全部成功返回 nil。
func (g *Group) Wait() error {
	g.wg.Wait()
	if g.cancel != nil {
		g.cancel()
	}
	return g.err
}

// SetLimit 限制本组同时活跃的 goroutine 数；n<0 表示不限制。须在提交任务前设置。
func (g *Group) SetLimit(n int) {
	if n < 0 {
		g.sem = nil
		return
	}
	g.sem = make(chan struct{}, n)
}
