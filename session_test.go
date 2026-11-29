package main

import (
	"bytes"
	"encoding/json"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// fakeAffinity binds sessions to auth indexes per provider and records calls.
type fakeAffinity struct {
	bound map[string]string // provider + "|" + session -> auth index
	mu    sync.Mutex
	calls []pluginapi.HostAffinityLookupRequest
}

func withAffinity(t *testing.T, bound map[string]string) *fakeAffinity {
	t.Helper()
	fake := &fakeAffinity{bound: bound}
	saved := affinityLookup
	affinityLookup = func(req pluginapi.HostAffinityLookupRequest) (pluginapi.HostAffinityLookupResponse, error) {
		fake.mu.Lock()
		fake.calls = append(fake.calls, req)
		fake.mu.Unlock()
		if idx, ok := fake.bound[req.Provider+"|"+req.SessionID]; ok {
			return pluginapi.HostAffinityLookupResponse{Status: pluginapi.HostAffinityStatusBound, AuthIndex: idx}, nil
		}
		return pluginapi.HostAffinityLookupResponse{Status: pluginapi.HostAffinityStatusUnbound}, nil
	}
	t.Cleanup(func() { affinityLookup = saved })
	return fake
}

func TestSessionBoundToAccount(t *testing.T) {
	withHostModels(t, sampleModels)
	withAffinity(t, map[string]string{"claude|s1": "abc"})
	got := lookupSession(defaultConfig(), "s1", "claude-opus-5-5", "")
	if got.Status != "bound" || got.AuthIndex != "abc" {
		t.Fatalf("session = %+v, want bound to abc", got)
	}
}

func TestSessionProviderResolution(t *testing.T) {
	withHostModels(t, sampleModels)
	fake := withAffinity(t, nil)

	lookupSession(defaultConfig(), "s", "haiku", "") // alias -> claude-haiku-5-5 on claude
	if last := fake.calls[len(fake.calls)-1]; last.Provider != "claude" || last.Model != "claude-haiku-5-5" {
		t.Fatalf("alias lookup = %+v", last)
	}
	lookupSession(defaultConfig(), "s", "gpt-6.2-sol", "Codex") // explicit provider wins
	if last := fake.calls[len(fake.calls)-1]; last.Provider != "codex" {
		t.Fatalf("explicit provider lookup = %+v", last)
	}
	before := len(fake.calls)
	got := lookupSession(defaultConfig(), "s", "unknown-model", "")
	if last := fake.calls[len(fake.calls)-1]; len(fake.calls) != before+1 || last.Provider != "mixed" {
		t.Fatalf("unknown model lookup = %+v", last)
	}
	if got.Status != "unbound" || got.AuthIndex != "" {
		t.Fatalf("session = %+v, want unbound", got)
	}
}

// A model served by two providers is looked up on each, preferred first.
func TestSessionTriesEveryProviderOfAModel(t *testing.T) {
	withHostModels(t, sampleModels) // claude-sonnet-5-5 on claude and antigravity
	fake := withAffinity(t, map[string]string{"antigravity|s": "ag-1"})
	got := lookupSession(defaultConfig(), "s", "claude-sonnet-5-5", "")
	if got.Status != "bound" || got.AuthIndex != "ag-1" {
		t.Fatalf("session = %+v", got)
	}
	if len(fake.calls) != 2 || fake.calls[0].Provider != "claude" {
		t.Fatalf("calls = %+v, want claude first then antigravity", fake.calls)
	}
}

func TestSessionLookupFailureIsUnsupported(t *testing.T) {
	withHostModels(t, sampleModels)
	saved := affinityLookup
	affinityLookup = func(pluginapi.HostAffinityLookupRequest) (pluginapi.HostAffinityLookupResponse, error) {
		return pluginapi.HostAffinityLookupResponse{}, errTest
	}
	t.Cleanup(func() { affinityLookup = saved })
	if got := lookupSession(defaultConfig(), "s", "claude-opus-5-5", ""); got.Status != "unsupported" {
		t.Fatalf("session = %+v, want unsupported", got)
	}
}

func TestUsageSessionsShareOneUpstreamFetch(t *testing.T) {
	resetPaceStore(t)
	withHostModels(t, []registeredModel{{"xai", "grok-5"}})
	withAffinity(t, map[string]string{"xai|alpha": "xai-1"})
	cfg, fake := usageServer(t, xaiPaceBody(10, time.Now().Add(48*time.Hour)))

	first := serveUsage(t, cfg, url.Values{"session": {"alpha"}, "model": {"grok-5"}}, contractLatest)
	second := serveUsage(t, cfg, url.Values{"session": {"beta"}, "model": {"grok-5"}}, contractLatest)
	if fake.calls != 1 {
		t.Fatalf("upstream quota reads = %d, want 1 for both sessions", fake.calls)
	}

	var a, b usageDocument
	if err := json.Unmarshal(first, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(second, &b); err != nil {
		t.Fatal(err)
	}
	if a.Session == nil || a.Session.Status != "bound" || a.Session.AuthIndex != "xai-1" {
		t.Fatalf("alpha session = %+v", a.Session)
	}
	if b.Session == nil || b.Session.Status != "unbound" {
		t.Fatalf("beta session = %+v", b.Session)
	}
	a.Session, b.Session = nil, nil
	ra, _ := json.Marshal(a)
	rb, _ := json.Marshal(b)
	if !bytes.Equal(ra, rb) {
		t.Fatalf("documents differ beyond session:\n%s\n%s", ra, rb)
	}

	// v1 never carries a session, and no parameters means no session for v2.
	if v1 := serveUsage(t, cfg, url.Values{"session": {"alpha"}, "model": {"grok-5"}}, contractV1); bytes.Contains(v1, []byte(`"session"`)) {
		t.Fatalf("v1 carries a session: %s", v1)
	}
	if plain := serveUsage(t, cfg, url.Values{}, contractLatest); bytes.Contains(plain, []byte(`"session"`)) {
		t.Fatalf("session attached without parameters: %s", plain)
	}
}
