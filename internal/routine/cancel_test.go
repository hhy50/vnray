package routine

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestOnCancelStoppedBeforeCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var called atomic.Bool
	stop := OnCancel(ctx, "test.cancel.stopped", func() { called.Store(true) })
	if got := gaugeFor("test.cancel.stopped").Value(); got != 0 {
		t.Fatalf("active before cancellation = %d, want 0", got)
	}
	stop()
	cancel()
	stop()
	if called.Load() {
		t.Fatal("stopped callback ran")
	}
}

func TestOnCancelWaitsForCallback(t *testing.T) {
	for _, alreadyCanceled := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancel_after_registration", true: "cancel_before_registration"}[alreadyCanceled], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if alreadyCanceled {
				cancel()
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			finished := false
			stop := OnCancel(ctx, "test.cancel.wait", func() {
				calls.Add(1)
				close(entered)
				<-release
				finished = true
			})
			cancel()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("callback did not start")
			}
			var waiters sync.WaitGroup
			waiters.Add(4)
			for range 4 {
				go func() {
					defer waiters.Done()
					stop()
					if !finished {
						t.Error("stop returned before callback completed")
					}
				}()
			}
			close(release)
			done := make(chan struct{})
			go func() { waiters.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("stop did not return")
			}
			stop()
			if calls.Load() != 1 {
				t.Fatalf("callback calls = %d, want 1", calls.Load())
			}
		})
	}
}

func TestOnCancelPanicUnblocksStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	entered := make(chan struct{})
	stop := OnCancel(ctx, "test.cancel.panic", func() {
		close(entered)
		panic("cancel callback")
	})
	cancel()
	<-entered
	done := make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("panic left stop blocked")
	}
	deadline := time.Now().Add(3 * time.Second)
	for gaugeFor("test.cancel.panic").Value() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("panicked callback did not exit")
		}
		time.Sleep(time.Millisecond)
	}
}
