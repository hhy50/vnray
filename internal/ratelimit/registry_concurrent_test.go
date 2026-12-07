package ratelimit

import (
	"sync"
	"testing"

	"github.com/hhy50/vnray/internal/identity"
)

func TestRegistryConcurrentIdentity(t *testing.T) {
	r := NewRegistry()
	const workers = 64
	pairs := make([]Pair, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			pairs[i] = r.Pair(identity.Identity{Key: "alice"})
		}()
	}
	close(start)
	wg.Wait()
	for i := range workers {
		if pairs[i] != pairs[0] {
			t.Fatal("one identity received multiple quotas")
		}
	}
	id := identity.Identity{Key: "alice"}
	r.Apply(id, 100, 200)
	r.Forget(id)
	next := r.Pair(id)
	if next.Up == pairs[0].Up || next.Down == pairs[0].Down || next.Stats == pairs[0].Stats {
		t.Fatal("forgotten identity retained runtime state")
	}
	if next.Up.Rate() != 0 || next.Down.Rate() != 0 {
		t.Fatal("new identity inherited limits")
	}
	if pairs[0].Up.Rate() != 100 || pairs[0].Down.Rate() != 200 {
		t.Fatal("forget changed an existing tunnel's quota")
	}
}
