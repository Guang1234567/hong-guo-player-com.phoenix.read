package parallel

import "context"

// Semaphore 并发名额信号量：限制同时进入临界区的并发数。
// 与 Group、singleflight 正交，不依赖项目内代码或第三方库，可整目录拷贝复用。
type Semaphore struct {
	ch chan struct{}
}

// NewSemaphore 构造容量为 n 的信号量；n 须为正数。
func NewSemaphore(n int) *Semaphore {
	if n < 1 {
		n = 1
	}
	return &Semaphore{ch: make(chan struct{}, n)}
}

// Acquire 获取一个名额；ctx 取消时返回 ctx.Err()，此时不占用名额。
func (s *Semaphore) Acquire(ctx context.Context) error {
	select {
	case s.ch <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Release 归还一个名额。
func (s *Semaphore) Release() {
	<-s.ch
}

// Run 在名额保护下执行 fn；获取失败返回 ctx.Err()，fn 返回后自动归还名额。
func (s *Semaphore) Run(ctx context.Context, fn func() error) error {
	if err := s.Acquire(ctx); err != nil {
		return err
	}
	defer s.Release()
	return fn()
}
