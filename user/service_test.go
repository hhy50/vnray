package user

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestRunSOCKSCancelDuringRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const stopAfter = retryInterval + time.Second
		ctx, cancel := context.WithTimeout(t.Context(), stopAfter)
		defer cancel()
		start := time.Now()
		if err := RunSOCKS(ctx, "", "", "127.0.0.1:0"); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != stopAfter {
			t.Fatalf("stopped after %v, want %v", elapsed, stopAfter)
		}
	})
}
