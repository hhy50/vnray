package core

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hhy50/vnray/internal/authkey"
	"github.com/hhy50/vnray/internal/routine"
)

type embeddedGrant struct {
	expires time.Time
	claimed atomic.Bool
	done    chan struct{}
	once    sync.Once
}

func (g *embeddedGrant) revoke() { g.once.Do(func() { close(g.done) }) }

func (u *embeddedUsers) grantDevice(parent *EmbeddedSession, ttl time.Duration) *EmbeddedSession {
	var secret [32]byte
	rand.Read(secret[:])
	g := &embeddedGrant{expires: time.Now().Add(ttl), done: make(chan struct{})}
	view := &EmbeddedSession{session: parent.session, key: base64.RawURLEncoding.EncodeToString(secret[:]), grant: g}
	id := authkey.UserKey(view.key).ID()
	u.byID.Store(id, view)
	routine.Go("embedded.grant.revoke", func() {
		defer u.byID.Delete(id)
		defer g.revoke()
		timer := time.NewTimer(ttl)
		defer timer.Stop()
		select {
		case <-parent.Done():
			return
		case <-g.done:
			return
		case <-timer.C:
			if !g.claimed.Swap(true) {
				return
			}
		}
		select {
		case <-parent.Done():
		case <-g.done:
		}
	})
	return view
}

func (v *EmbeddedSession) claim() bool {
	if v.grant == nil {
		return true
	}
	return time.Now().Before(v.grant.expires) && v.grant.claimed.CompareAndSwap(false, true)
}
