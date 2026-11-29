package main

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strconv"
	"testing"
	"time"
)

// served records that key's request in session was served by authIndex.
func served(key, session, provider, model, authIndex string, at time.Time, failed bool) {
	sessions.observe(usageRecord{
		APIKey: key, SessionID: session, Provider: provider, Model: model,
		AuthIndex: authIndex, RequestedAt: at.Format(time.RFC3339Nano), Failed: failed,
	})
}

func TestLastServedReportsTheFallbackAccount(t *testing.T) {
	resetSessions(t)
	now := time.Now()
	// A was bound, then went into cooldown: its attempt failed and B served.
	served("k", "s1", "codex", "gpt-5.6-sol", "A", now.Add(-time.Minute), false)
	served("k", "s1", "codex", "gpt-5.6-sol", "A", now.Add(-time.Second), true)
	served("k", "s1", "codex", "gpt-5.6-sol", "B", now, false)

	got := attachLastServed(nil, testClient("k"), "s1")
	if got == nil || got.LastServed == nil || got.LastServed.AuthIndex != "B" || got.LastServed.Provider != "codex" {
		t.Fatalf("lastServed = %+v", got)
	}
	if got.LastServed.At != now.UTC().Format(time.RFC3339) {
		t.Fatalf("at = %q", got.LastServed.At)
	}
	// Without a model no lookup is made: the binding carries no status.
	raw, _ := json.Marshal(got)
	if bytes.Contains(raw, []byte(`"status"`)) {
		t.Fatalf("status reported without a lookup: %s", raw)
	}
}

func TestLastServedIgnoresAnOlderRecordArrivingLate(t *testing.T) {
	resetSessions(t)
	now := time.Now()
	served("k", "s1", "codex", "m", "B", now, false)
	served("k", "s1", "codex", "m", "A", now.Add(-time.Minute), false)
	if got, ok := sessions.lastServedFor("s1", digestKey("k")); !ok || got.authIndex != "B" {
		t.Fatalf("lastServed = %+v %v", got, ok)
	}
}

func TestLastServedIsInvisibleToAnotherKey(t *testing.T) {
	resetSessions(t)
	served("k", "s1", "codex", "m", "B", time.Now(), false)
	if got := attachLastServed(nil, testClient("other"), "s1"); got != nil {
		t.Fatalf("another key sees %+v", got)
	}
	// Even a key that used the session sees only its own requests.
	served("other", "s1", "codex", "m", "C", time.Now(), false)
	if got := attachLastServed(nil, testClient("other"), "s1"); got == nil || got.LastServed.AuthIndex != "C" {
		t.Fatalf("other key sees %+v", got)
	}
	if got := attachLastServed(nil, testClient("k"), "s1"); got == nil || got.LastServed.AuthIndex != "B" {
		t.Fatalf("first key sees %+v", got)
	}
}

func TestLastServedIsEvicted(t *testing.T) {
	resetSessions(t)
	clock := time.Now()
	sessions.now = func() time.Time { return clock }

	served("k", "old", "codex", "m", "A", clock, false)
	clock = clock.Add(sessionLedgerTTL + time.Minute)
	if _, ok := sessions.lastServedFor("old", digestKey("k")); ok {
		t.Fatal("lastServed survives the TTL")
	}

	// The least recently used session is dropped once the ledger is full.
	served("k", "first", "codex", "m", "A", clock, false)
	for i := 0; i < sessionLedgerMax; i++ {
		clock = clock.Add(time.Millisecond)
		served("k", "s"+strconv.Itoa(i), "codex", "m", "A", clock, false)
	}
	if len(sessions.entries) > sessionLedgerMax {
		t.Fatalf("ledger holds %d sessions", len(sessions.entries))
	}
	if _, ok := sessions.lastServedFor("first", digestKey("k")); ok {
		t.Fatal("the least recently used session was not evicted")
	}

	// A key trimmed from a session takes its lastServed with it.
	for i := 0; i < sessionKeysMax+2; i++ {
		clock = clock.Add(time.Millisecond)
		served("k"+strconv.Itoa(i), "shared", "codex", "m", "A", clock, false)
	}
	e := sessions.entries["shared"]
	if len(e.served) > sessionKeysMax {
		t.Fatalf("entry keeps %d lastServed records", len(e.served))
	}
	if _, ok := sessions.lastServedFor("shared", digestKey("k0")); ok {
		t.Fatal("a trimmed key still has a lastServed")
	}
}

func TestUsageDocumentCarriesLastServed(t *testing.T) {
	resetPaceStore(t)
	resetSessions(t)
	withHostModels(t, []registeredModel{{"xai", "grok-5"}})
	withAffinity(t, map[string]string{"xai|grok-5|alpha": "xai-1"})
	cfg, _ := usageServer(t, xaiPaceBody(10, time.Now().Add(48*time.Hour)))
	served("k", "alpha", "xai", "grok-5", "xai-2", time.Now(), false)

	var doc usageDocument
	body := serveUsage(t, cfg, url.Values{"session": {"alpha"}, "model": {"grok-5"}}, contractLatest)
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	s := doc.Session
	if s == nil || s.Status != "bound" || s.AuthIndex != "xai-1" || s.LastServed == nil || s.LastServed.AuthIndex != "xai-2" {
		t.Fatalf("session = %+v (%s)", s, body)
	}

	// Session alone: lastServed without a host lookup.
	body = serveUsage(t, cfg, url.Values{"session": {"alpha"}}, contractLatest)
	doc = usageDocument{}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Session == nil || doc.Session.Status != "" || doc.Session.LastServed == nil {
		t.Fatalf("session-only = %+v", doc.Session)
	}

	if v1 := serveUsage(t, cfg, url.Values{"session": {"alpha"}, "model": {"grok-5"}}, contractV1); bytes.Contains(v1, []byte(`lastServed`)) {
		t.Fatalf("v1 carries lastServed: %s", v1)
	}
}
