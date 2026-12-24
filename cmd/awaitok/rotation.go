package main

import (
	"awaitok/internal/activity"
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"crypto/sha256"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
)

// Only the signal handler publishes new snapshots. In-flight requests can
// finish with the old signer. Never rebind a key ID during this process.
type signingKeys struct {
	current atomic.Pointer[map[string]webhook.Signer]
	seen    map[string][32]byte
}

func newSigningKeys(initial map[string]webhook.Signer) *signingKeys {
	k := &signingKeys{seen: make(map[string][32]byte)}
	k.publish(initial)
	return k
}

func (k *signingKeys) get(profile string) webhook.Signer { return (*k.current.Load())[profile] }

func (k *signingKeys) publish(next map[string]webhook.Signer) bool {
	seen := maps.Clone(k.seen)
	pin := func(id string, raw []byte) bool {
		fp := sha256.Sum256(raw)
		if prior, ok := seen[id]; ok && prior != fp {
			return false
		}
		seen[id] = fp
		return true
	}
	for _, s := range next {
		if s.MLDSAKey != nil && !pin("ml:"+s.MLDSAKeyID, s.MLDSAKey.PublicKey().Bytes()) {
			return false
		}
		if s.Ed25519Key != nil && !pin("ed:"+s.Ed25519KeyID, s.Ed25519Key[32:]) {
			return false
		}
	}
	k.seen = seen
	k.current.Store(&next)
	return true
}

func (k *signingKeys) reload(path string) bool {
	d, err := catalog.Load(path)
	if err != nil {
		return false
	}
	next, err := d.LoadSigners()
	if err != nil || !maps.EqualFunc(*k.current.Load(), next, func(a, b webhook.Signer) bool { return a.Profile == b.Profile }) {
		return false
	}
	return k.publish(next)
}

func (k *signingKeys) watch(path string) func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range ch {
			if k.reload(path) {
				activity.Log(slog.LevelInfo, "delivery", "signers_reloaded")
			} else {
				activity.Log(slog.LevelWarn, "delivery", "signer_reload_rejected")
			}
		}
	}()
	return func() { signal.Stop(ch); close(ch); <-done }
}
