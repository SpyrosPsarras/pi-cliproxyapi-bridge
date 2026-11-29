package main

import (
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Review 2, finding 1: two host identities that share a suffix are different
// sessions. A key that used one of them learns nothing about the other, and
// the host is asked about the exact identity the key was seen using.
func TestSessionSameSuffixInAnotherNamespaceIsNotOwned(t *testing.T) {
	resetSessions(t)
	withHostModels(t, sampleModels)
	fake := withAffinity(t, map[string]string{
		"claude|claude-opus-5-5|codex:X":  "victim",
		"claude|claude-opus-5-5|claude:X": "mine",
	})
	used("key-a", "codex:X", "claude", "claude-opus-5-5", "")
	used("key-b", "claude:X", "claude", "claude-opus-5-5", "")

	calls := fake.callCount()
	if got := lookupSession(defaultConfig(), testClient("key-b"), "codex:X", "claude-opus-5-5", ""); got.Status != "unbound" || got.AuthIndex != "" {
		t.Fatalf("key-b asking for key-a's identity sees %+v, want unbound", got)
	}
	if fake.callCount() != calls {
		t.Fatal("the host was asked about an identity the caller never used")
	}

	// The unprefixed convenience id selects the caller's own observation.
	if got := lookupSession(defaultConfig(), testClient("key-b"), "X", "claude-opus-5-5", ""); got.Status != "bound" || got.AuthIndex != "mine" {
		t.Fatalf("key-b by bare id sees %+v, want bound to mine", got)
	}
	if got := lookupSession(defaultConfig(), testClient("key-a"), "X", "claude-opus-5-5", ""); got.Status != "bound" || got.AuthIndex != "victim" {
		t.Fatalf("key-a by bare id sees %+v, want bound to victim", got)
	}
	for _, c := range fake.calls {
		if c.SessionID != "codex:X" && c.SessionID != "claude:X" {
			t.Fatalf("host asked with %q, want an exact observed identity", c.SessionID)
		}
	}
}

// A bare id that names two identities the key used cannot pick one; the
// session reads as unbound and the host is not asked.
func TestSessionBareIDMatchingTwoIdentitiesIsUnbound(t *testing.T) {
	resetSessions(t)
	withHostModels(t, sampleModels)
	fake := withAffinity(t, map[string]string{"claude|claude-opus-5-5|codex:X": "a"})
	used("k", "codex:X", "claude", "claude-opus-5-5", "")
	used("k", "claude:X", "claude", "claude-opus-5-5", "")

	if got := lookupSession(defaultConfig(), testClient("k"), "X", "claude-opus-5-5", ""); got.Status != "unbound" {
		t.Fatalf("bare id over two identities = %+v, want unbound", got)
	}
	if fake.callCount() != 0 {
		t.Fatal("the host was asked although ownership is not provable")
	}
	if got := lookupSession(defaultConfig(), testClient("k"), "codex:X", "claude-opus-5-5", ""); got.Status != "bound" || got.AuthIndex != "a" {
		t.Fatalf("exact identity = %+v, want bound to a", got)
	}
}

// Review 3, finding 1: an observation without a known prefix cannot be
// asked about exactly, because the host expands a bare id across every
// prefix and its answer does not say which identity matched. Such a session
// reads as unbound and the host is not asked, whether the caller uses the
// bare id or a prefixed form of it.
func TestSessionBareObservationIsUnboundWithoutAsking(t *testing.T) {
	resetSessions(t)
	withHostModels(t, sampleModels)
	// The host would answer the bare id with another namespace's binding.
	fake := withAffinity(t, map[string]string{"claude|claude-opus-5-5|X": "victim"})
	used("k", "X", "claude", "claude-opus-5-5", "")

	for _, asked := range []string{"X", "codex:X", "claude:X"} {
		if got := lookupSession(defaultConfig(), testClient("k"), asked, "claude-opus-5-5", ""); got.Status != "unbound" || got.AuthIndex != "" {
			t.Fatalf("bare observation asked as %q = %+v, want unbound", asked, got)
		}
	}
	if n := fake.callCount(); n != 0 {
		t.Fatalf("the host was asked %d times about an identity it cannot look up exactly", n)
	}
}

// A key's permission expires with its own last request in the session;
// another key's traffic in the same session does not keep it alive.
func TestSessionOwnershipExpiresPerKey(t *testing.T) {
	resetSessions(t)
	withHostModels(t, sampleModels)
	withAffinity(t, map[string]string{"claude|claude-opus-5-5|claude:s": "abc"})
	now := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	sessions.now = func() time.Time { return now }

	used("key-a", "claude:s", "claude", "claude-opus-5-5", "")
	now = now.Add(sessionLedgerTTL - time.Hour)
	used("key-b", "claude:s", "claude", "claude-opus-5-5", "")
	now = now.Add(2 * time.Hour) // key-a is past the TTL, key-b is not

	if got := lookupSession(defaultConfig(), testClient("key-a"), "s", "claude-opus-5-5", ""); got.Status != "unbound" {
		t.Fatalf("expired key sees %+v, want unbound", got)
	}
	if got := lookupSession(defaultConfig(), testClient("key-b"), "s", "claude-opus-5-5", ""); got.Status != "bound" {
		t.Fatalf("active key sees %+v, want bound", got)
	}
}

// A failed request never served the session, so it proves no ownership.
func TestSessionFailedRequestDoesNotEstablishOwnership(t *testing.T) {
	resetSessions(t)
	withHostModels(t, sampleModels)
	fake := withAffinity(t, map[string]string{"claude|claude-opus-5-5|s": "abc"})
	sessions.observe(usageRecord{APIKey: "k", SessionID: "s", Provider: "claude", Model: "claude-opus-5-5", Failed: true})

	if got := lookupSession(defaultConfig(), testClient("k"), "s", "claude-opus-5-5", ""); got.Status != pluginapi.HostAffinityStatusUnbound {
		t.Fatalf("session after a failed request = %+v, want unbound", got)
	}
	if fake.callCount() != 0 {
		t.Fatal("the host was asked on the strength of a failed request")
	}
}
