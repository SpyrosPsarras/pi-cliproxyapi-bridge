package main

import (
	"encoding/json"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func serveWellKnown(t *testing.T, st *pluginState, contract int) []byte {
	t.Helper()
	raw, err := handleWellKnown(st, url.Values{}, contract)
	if err != nil {
		t.Fatal(err)
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("envelope: %v %s", err, raw)
	}
	var resp pluginapi.ManagementResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatal(err)
	}
	return resp.Body
}

// Aliases come from the same freshness-bounded resolver as routing, not from
// the discovery cache: a retirement shows up while that cache is still warm,
// and v1 neither changes nor pays for the alias lookup.
func TestWellKnownAliasesFollowTheRouterWhileTheCacheIsWarm(t *testing.T) {
	st := installState(t, defaultConfig())
	base, err := json.Marshal(discoveryDocument{SchemaVersion: 1, BuiltinProviders: map[string]builtinProvider{}, CustomModelPool: []customModel{{ID: "m"}}})
	if err != nil {
		t.Fatal(err)
	}
	st.cache.put("well-known", base, time.Hour)

	var fetches atomic.Int32
	models := []registeredModel{{"claude", "claude-opus-5-5"}}
	c := newHostModelCatalog(func() ([]registeredModel, error) {
		fetches.Add(1)
		return models, nil
	})
	useCatalog(t, c)

	v1 := serveWellKnown(t, st, contractV1)
	if fetches.Load() != 0 {
		t.Fatalf("v1 looked up aliases (%d fetches)", fetches.Load())
	}
	if string(v1) != string(shapeDiscovery(base, contractV1)) {
		t.Fatalf("v1 changed:\n%s", v1)
	}

	if v2 := serveWellKnown(t, st, contractLatest); !strings.Contains(string(v2), `{"alias":"opus","model":"claude-opus-5-5","provider":"claude","pattern":"^claude-opus-(\\d+)(?:-(\\d+))?$"}`) {
		t.Fatalf("v2 lacks the current opus resolution: %s", v2)
	}

	// The model is retired; the next catalogue refresh drops it while the
	// discovery document is still cached.
	clock := &fakeClock{now: time.Now().Add(2 * time.Minute)}
	models = nil
	c.now = clock.Now
	c.get()
	settle(t, c)
	if v2 := serveWellKnown(t, st, contractLatest); strings.Contains(string(v2), `"opus"`) {
		t.Fatalf("v2 still publishes the retired opus target: %s", v2)
	}
}
