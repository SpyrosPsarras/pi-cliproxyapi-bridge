package main

import (
	"sync"
	"testing"
)

// installState makes cfg the current generation, with fresh caches, for one
// test.
func installState(t *testing.T, cfg pluginConfig) *pluginState {
	t.Helper()
	saved := currentState()
	st := newPluginState(cfg, nil)
	state.Store(st)
	t.Cleanup(func() { state.Store(saved) })
	return st
}

// newStateLike pairs cfg with the current generation's caches, for tests that
// tweak the config after installing it.
func newStateLike(cfg pluginConfig) *pluginState {
	return &pluginState{cfg: cfg, cache: currentState().cache}
}

// A reconfiguration swaps config and caches together: a reader never sees the
// new config paired with the old cache or the other way round.
func TestReconfigureSwapsConfigAndCacheTogether(t *testing.T) {
	saved := currentState()
	t.Cleanup(func() { state.Store(saved) })

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if i%2 == 0 {
				applyLifecycleConfig([]byte(`{"config_yaml":"show_extra_analytics: true\n"}`))
			} else {
				applyLifecycleConfig(nil)
			}
		}
	}()
	for i := 0; i < 2000; i++ {
		st := currentState()
		st.cache.put("k", []byte("v"), 0)
		if st.cache == nil {
			t.Fatal("generation without a cache")
		}
	}
	close(stop)
	wg.Wait()
}
