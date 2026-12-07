// Package eventbus 提供管理面变更事件的同步总线：用户、客户端、插件三类写口
// 在变更落库成功后发布事件，运行时消费者以监听器身份订阅，替代点对点的回调注册。
package eventbus

import "sync"

// Handler 是订阅一个事件的回调。
type Handler[T any] func(T)

// Bus 是泛型同步事件总线：Publish 在调用方协程上按注册顺序依次执行全部订阅者，
// 不复制事件、不排队、不重试。零值可用。
type Bus[T any] struct {
	mu   sync.RWMutex
	subs []Handler[T]
}

// Subscribe 注册一个订阅者；须在开始 Publish 之前完成（装配期注册、运行期发布），
// 订阅表注册后只追加，运行期不加锁写。
func (b *Bus[T]) Subscribe(fn Handler[T]) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subs = append(b.subs, fn)
}

// Publish 同步分发给全部订阅者；订阅者在写路径上执行，必须快速返回，
// 不得阻塞、不得反向 Publish 同一条事件。
func (b *Bus[T]) Publish(e T) {
	b.mu.RLock()
	subs := make([]Handler[T], len(b.subs))
	copy(subs, b.subs)
	b.mu.RUnlock()
	for _, fn := range subs {
		fn(e)
	}
}
