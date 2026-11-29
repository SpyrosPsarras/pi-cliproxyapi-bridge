package main

import (
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// holdAuthModels makes host.auth.models block until the returned release is
// called, counting native calls. Cleanup releases it and waits until the
// held call has finished, so no later test joins it.
func holdAuthModels(t *testing.T, models map[string][]string) (calls *atomic.Int32, release func()) {
	t.Helper()
	calls = &atomic.Int32{}
	gate := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }

	saved, savedWait := authModelsFetcher, authModelsWait
	authModelsFetcher = func() (map[string][]string, error) {
		calls.Add(1)
		<-gate
		return models, nil
	}
	authModelsWait = 50 * time.Millisecond
	t.Cleanup(func() {
		release()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			authModelsMu.Lock()
			idle := authModelsInFlight == nil
			authModelsMu.Unlock()
			if idle {
				break
			}
		}
		authModelsFetcher, authModelsWait = saved, savedWait
	})
	return calls, release
}

// Review 3, finding 3: a stalled host.auth.models never holds up a quota
// refresh. v1 and v2 are served from cold caches while the call is held,
// repeated misses and new configurations add no native calls, and once the
// host answers a later refresh scopes the tier again.
func TestStalledAuthModelsNeverBlocksQuota(t *testing.T) {
	resetPaceStore(t)
	files := `{"files":[
		{"auth_index":"xai-1","id":"one.json","provider":"xai","priority":100},
		{"auth_index":"xai-2","id":"two.json","provider":"xai","priority":50}]}`
	withHostModels(t, []registeredModel{{"xai", "grok-5"}, {"xai", "grok-5-mini"}})
	calls, release := holdAuthModels(t, map[string][]string{"xai-1": {"grok-5"}, "xai-2": {"grok-5", "grok-5-mini"}})

	// Each fresh state is a cold cache, as after a reconfiguration.
	serve := func(contract int, model string) usageDocument {
		t.Helper()
		st := newPluginState(generationServer(t, files), nil)
		type result struct {
			raw []byte
			err error
		}
		done := make(chan result, 1)
		go func() {
			raw, err := handleUsage(st, testClient("k"), url.Values{"model": {model}}, contract)
			done <- result{raw, err}
		}()
		select {
		case r := <-done:
			return decodeUsage(t, r.raw, r.err)
		case <-time.After(5 * time.Second):
			t.Fatalf("contract %d quota refresh blocked on host.auth.models", contract)
			return usageDocument{}
		}
	}

	if doc := serve(1, ""); doc.SchemaVersion != 1 || len(doc.Accounts) != 2 {
		t.Fatalf("v1 while held = %+v", doc)
	}
	for i := 0; i < 3; i++ {
		// Without registrations the tier is the provider-level estimate.
		if got := activeOf(t, serve(contractLatest, "grok-5-mini")); got != "xai-1" {
			t.Fatalf("v2 while held: active = %q, want the provider-level xai-1", got)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("native host.auth.models calls while held = %d, want 1", n)
	}

	release()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		authModelsMu.Lock()
		idle := authModelsInFlight == nil
		authModelsMu.Unlock()
		if idle {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the released call never finished")
		}
	}
	if got := activeOf(t, serve(contractLatest, "grok-5-mini")); got != "xai-2" {
		t.Fatalf("v2 after release: active = %q, want xai-2 scoped to the model", got)
	}
}
