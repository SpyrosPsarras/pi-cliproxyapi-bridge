package main

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// fakeAffinity binds sessions to auth indexes the way the host keys them, by
// provider, model and session, and records calls.
type fakeAffinity struct {
	bound map[string]string // provider + "|" + model + "|" + session -> auth index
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
		if idx, ok := fake.bound[req.Provider+"|"+req.Model+"|"+req.SessionID]; ok {
			return pluginapi.HostAffinityLookupResponse{Status: pluginapi.HostAffinityStatusBound, AuthIndex: idx}, nil
		}
		return pluginapi.HostAffinityLookupResponse{Status: pluginapi.HostAffinityStatusUnbound}, nil
	}
	t.Cleanup(func() { affinityLookup = saved })
	return fake
}

func (f *fakeAffinity) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// resetSessions gives one test an empty session ledger.
func resetSessions(t *testing.T) {
	t.Helper()
	saved := sessions
	sessions = newSessionLedger()
	t.Cleanup(func() { sessions = saved })
}

// testClient is an authenticated client for one raw key.
func testClient(key string) authenticatedClient {
	return authenticatedClient{KeyHint: maskKey(key), Permissions: []string{permissionUsage}, key: digestKey(key)}
}

// used records that key sent a request in session, served by provider/model.
func used(key, session, provider, model, alias string) {
	sessions.observe(usageRecord{APIKey: key, SessionID: session, Provider: provider, Model: model, Alias: alias})
}

func TestSessionBoundToAccount(t *testing.T) {
	resetSessions(t)
	withHostModels(t, sampleModels)
	withAffinity(t, map[string]string{"claude|claude-opus-5-5|claude:s1": "abc"})
	used("key-a", "claude:s1", "claude", "claude-opus-5-5", "")
	got := lookupSession(defaultConfig(), testClient("key-a"), "s1", "claude-opus-5-5", "")
	if got.Status != "bound" || got.AuthIndex != "abc" {
		t.Fatalf("session = %+v, want bound to abc", got)
	}
}

// Finding 5: a second key that knows the session id learns nothing, and the
// host is not even asked.
func TestSessionBindingIsVisibleOnlyToTheKeyThatUsedIt(t *testing.T) {
	resetSessions(t)
	withHostModels(t, sampleModels)
	// The host is asked about the exact identity key-a was served under.
	fake := withAffinity(t, map[string]string{"claude|claude-opus-5-5|claude:s1": "abc"})
	used("key-a", "claude:s1", "claude", "claude-opus-5-5", "")

	if got := lookupSession(defaultConfig(), testClient("key-a"), "s1", "claude-opus-5-5", ""); got.Status != "bound" {
		t.Fatalf("owner sees %+v, want bound", got)
	}
	calls := fake.callCount()
	got := lookupSession(defaultConfig(), testClient("key-b"), "s1", "claude-opus-5-5", "")
	if got.Status != "unbound" || got.AuthIndex != "" {
		t.Fatalf("another key sees %+v, want unbound", got)
	}
	if fake.callCount() != calls {
		t.Fatal("the host was asked about a session the caller never used")
	}
	if got := lookupSession(defaultConfig(), testClient("key-b"), "never-seen", "claude-opus-5-5", ""); got.Status != "unbound" {
		t.Fatalf("unknown session = %+v", got)
	}
}

// Finding 6: an explicit provider does not stop the alias from resolving to
// the model the host keyed the binding by.
func TestSessionAliasWithExplicitProvider(t *testing.T) {
	resetSessions(t)
	withHostModels(t, sampleModels)
	fake := withAffinity(t, map[string]string{"claude|claude-haiku-5-5|claude:s": "h-1"})
	used("k", "claude:s", "claude", "claude-haiku-5-5", "haiku")

	got := lookupSession(defaultConfig(), testClient("k"), "s", "haiku", "Claude")
	if got.Status != "bound" || got.AuthIndex != "h-1" {
		t.Fatalf("session = %+v, want bound to h-1", got)
	}
	for _, c := range fake.calls {
		if c.Model != "claude-haiku-5-5" || c.Provider != "claude" {
			t.Fatalf("lookup %+v, want only claude/claude-haiku-5-5", c)
		}
	}
}

// Finding 6: a concrete model bound to different accounts on two providers
// is ambiguous, whatever the provider preference; the same account on both
// is bound.
func TestSessionConflictingProvidersIsAmbiguous(t *testing.T) {
	resetSessions(t)
	withHostModels(t, sampleModels) // claude-sonnet-5-5 on claude and antigravity
	withAffinity(t, map[string]string{
		"claude|claude-sonnet-5-5|claude:s":      "c-1",
		"antigravity|claude-sonnet-5-5|claude:s": "ag-1",
		"claude|claude-sonnet-5-5|claude:t":      "same",
		"antigravity|claude-sonnet-5-5|claude:t": "same",
	})
	used("k", "claude:s", "claude", "claude-sonnet-5-5", "")
	used("k", "claude:t", "claude", "claude-sonnet-5-5", "")
	if got := lookupSession(defaultConfig(), testClient("k"), "s", "claude-sonnet-5-5", ""); got.Status != "ambiguous" || got.AuthIndex != "" {
		t.Fatalf("conflicting bindings = %+v, want ambiguous", got)
	}
	if got := lookupSession(defaultConfig(), testClient("k"), "t", "claude-sonnet-5-5", ""); got.Status != "bound" || got.AuthIndex != "same" {
		t.Fatalf("agreeing bindings = %+v, want bound to same", got)
	}
	if got := lookupSession(defaultConfig(), testClient("k"), "s", "claude-sonnet-5-5", "antigravity"); got.Status != "bound" || got.AuthIndex != "ag-1" {
		t.Fatalf("explicit provider = %+v, want bound to ag-1", got)
	}
}

func TestSessionProviderResolution(t *testing.T) {
	resetSessions(t)
	withHostModels(t, sampleModels)
	fake := withAffinity(t, nil)
	used("k", "claude:s", "", "", "")

	lookupSession(defaultConfig(), testClient("k"), "s", "haiku", "") // alias -> claude-haiku-5-5 on claude
	if last := fake.calls[len(fake.calls)-1]; last.Provider != "claude" || last.Model != "claude-haiku-5-5" {
		t.Fatalf("alias lookup = %+v", last)
	}
	lookupSession(defaultConfig(), testClient("k"), "s", "gpt-6.2-sol", "Codex") // explicit provider wins
	if last := fake.calls[len(fake.calls)-1]; last.Provider != "codex" {
		t.Fatalf("explicit provider lookup = %+v", last)
	}
	before := len(fake.calls)
	got := lookupSession(defaultConfig(), testClient("k"), "s", "unknown-model", "")
	if last := fake.calls[len(fake.calls)-1]; len(fake.calls) != before+1 || last.Provider != "mixed" {
		t.Fatalf("unknown model lookup = %+v", last)
	}
	if got.Status != "unbound" || got.AuthIndex != "" {
		t.Fatalf("session = %+v, want unbound", got)
	}
}

func TestSessionLookupFailureIsUnsupported(t *testing.T) {
	resetSessions(t)
	withHostModels(t, sampleModels)
	used("k", "claude:s", "claude", "claude-opus-5-5", "")
	saved := affinityLookup
	affinityLookup = func(pluginapi.HostAffinityLookupRequest) (pluginapi.HostAffinityLookupResponse, error) {
		return pluginapi.HostAffinityLookupResponse{}, errTest
	}
	t.Cleanup(func() { affinityLookup = saved })
	if got := lookupSession(defaultConfig(), testClient("k"), "s", "claude-opus-5-5", ""); got.Status != "unsupported" {
		t.Fatalf("session = %+v, want unsupported", got)
	}
}

// The ledger stays bounded however many sessions pass through.
func TestSessionLedgerIsBounded(t *testing.T) {
	l := newSessionLedger()
	for i := 0; i < sessionLedgerMax+50; i++ {
		l.observe(usageRecord{APIKey: "k", SessionID: "s" + strconv.Itoa(i), Provider: "claude", Model: "m"})
	}
	if len(l.entries) > sessionLedgerMax {
		t.Fatalf("ledger holds %d sessions, max %d", len(l.entries), sessionLedgerMax)
	}
	for i := 0; i < sessionKeysMax+3; i++ {
		l.observe(usageRecord{APIKey: "k" + strconv.Itoa(i), SessionID: "shared", Provider: "claude", Model: "m" + strconv.Itoa(i)})
	}
	for i := 0; i < sessionIdentitiesMax+3; i++ {
		l.observe(usageRecord{APIKey: "k0", SessionID: sessionPrefixes[i] + "shared", Provider: "claude", Model: "m"})
	}
	for i := 0; i < sessionRoutesMax+3; i++ {
		l.observe(usageRecord{APIKey: "k0", SessionID: "shared", Provider: "claude", Model: "r" + strconv.Itoa(i)})
	}
	e := l.entries["shared"]
	if len(e.seen) > sessionKeysMax {
		t.Fatalf("entry holds %d keys, max %d", len(e.seen), sessionKeysMax)
	}
	for _, byIdentity := range e.seen {
		if len(byIdentity) > sessionIdentitiesMax {
			t.Fatalf("key holds %d identities, max %d", len(byIdentity), sessionIdentitiesMax)
		}
		for _, obs := range byIdentity {
			if len(obs.routes) > sessionRoutesMax {
				t.Fatalf("identity holds %d routes, max %d", len(obs.routes), sessionRoutesMax)
			}
		}
	}
}

func TestUsageSessionsShareOneUpstreamFetch(t *testing.T) {
	resetPaceStore(t)
	resetSessions(t)
	withHostModels(t, []registeredModel{{"xai", "grok-5"}})
	withAffinity(t, map[string]string{"xai|grok-5|header:alpha": "xai-1"})
	cfg, fake := usageServer(t, xaiPaceBody(10, time.Now().Add(48*time.Hour)))
	used("k", "header:alpha", "xai", "grok-5", "")
	used("k", "header:beta", "xai", "grok-5", "")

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
