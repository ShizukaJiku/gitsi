// Package par runs a bounded number of independent tasks at a time.
package par

import (
	"context"
	"sync"
)

// Each calls task for 0..n-1 with at most limit running. The first failure cancels the context of the others, no new task
// starts, and that failure is returned once the running ones end.
func Each(ctx context.Context, limit, n int, task func(ctx context.Context, i int) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wait  sync.WaitGroup
		once  sync.Once
		first error
	)
	slots := make(chan struct{}, max(limit, 1))
	for i := range n {
		slots <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		wait.Go(func() {
			defer func() { <-slots }()
			if err := task(ctx, i); err != nil {
				once.Do(func() { first = err; cancel() })
			}
		})
	}
	wait.Wait()
	if first != nil {
		return first
	}
	return context.Cause(ctx)
}
