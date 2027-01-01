package user

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestEmbeddedRetryAndCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var s Service
		attempts := 0
		start := time.Now()
		s.Run(ctx, "", "", func(err error) {
			if err == nil {
				t.Fatal("empty key accepted")
			}
			attempts++
			if attempts == 2 {
				cancel()
			}
		})
		if attempts != 2 || time.Since(start) != retryInterval || s.active.Load() != nil {
			t.Fatalf("attempts=%d elapsed=%v", attempts, time.Since(start))
		}
	})
}
