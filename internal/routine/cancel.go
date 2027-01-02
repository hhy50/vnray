package routine

import (
	"context"
	"sync"
)

// OnCancel 在 ctx 取消后启动受保护的回调，返回幂等的停止函数，等待已启动的回调结束。
func OnCancel(ctx context.Context, name string, fn func()) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		Go(name, func() {
			defer close(done)
			fn()
		})
	})
	var once sync.Once
	return func() {
		once.Do(func() {
			if !stop() {
				<-done
			}
		})
	}
}
