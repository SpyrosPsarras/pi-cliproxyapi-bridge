package main

import (
	"crypto/sha256"
	"strings"
	"sync"
	"time"
)

// The session ledger is the trusted record of who used which session. The
// host's affinity lookup is keyed by provider, model and session only, so
// without it any usage-authorized key that learns a session id could read
// that session's account binding. The ledger is fed from usage.handle, whose
// records carry the authenticated client key, the session and the provider
// and model that actually served the request.

const (
	// sessionLedgerTTL is how long a session is remembered after its last
	// request.
	sessionLedgerTTL = 24 * time.Hour
	// sessionLedgerMax bounds the sessions remembered; the least recently
	// used is forgotten first.
	sessionLedgerMax = 4096
	// sessionKeysMax and sessionRoutesMax bound one session's entry.
	sessionKeysMax   = 4
	sessionRoutesMax = 8
)

// sessionPrefixes are the identity prefixes the host may put in front of a
// session id (sdk/cliproxy/session.CandidateSessionPrefixes in v8.1.8). A
// client and a usage record can name the same session with or without one.
var sessionPrefixes = []string{
	"lcp:v1:", "lcp:",
	"codex:", "claude:", "header:", "session:",
	"affinity:", "slot:", "task:", "conv:",
	"thread:", "clientreq:", "geminicache:",
	"pck:", "user:", "execution:", "agy:", "derived:",
}

func bareSessionID(id string) string {
	id = strings.TrimSpace(id)
	for _, p := range sessionPrefixes {
		if strings.HasPrefix(id, p) {
			return id[len(p):]
		}
	}
	return id
}

type keyDigest [sha256.Size]byte

// digestKey identifies a client key without keeping the key itself.
func digestKey(key string) keyDigest {
	return sha256.Sum256([]byte(strings.TrimSpace(key)))
}

// sessionRoute is a provider and model that served a session, with the alias
// the client asked for, if any.
type sessionRoute struct {
	provider string
	model    string
	alias    string
}

// servedRecord is the account that served a client key's latest successful
// request in a session.
type servedRecord struct {
	authIndex string
	provider  string
	model     string
	at        time.Time
}

type sessionEntry struct {
	keys   map[keyDigest]time.Time
	routes map[sessionRoute]time.Time
	// served is kept per client key, so one key never sees the account
	// another key's requests were served by. Its keys are a subset of keys.
	served   map[keyDigest]servedRecord
	lastSeen time.Time
}

type sessionLedger struct {
	mu      sync.Mutex
	entries map[string]*sessionEntry
	now     func() time.Time
}

func newSessionLedger() *sessionLedger {
	return &sessionLedger{entries: map[string]*sessionEntry{}}
}

// sessions survives reconfiguration: it describes traffic, not settings.
var sessions = newSessionLedger()

func (l *sessionLedger) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

// observe records one served request. Records without a client key or a
// session prove nothing and are ignored.
func (l *sessionLedger) observe(rec usageRecord) {
	session := bareSessionID(rec.SessionID)
	if session == "" || strings.TrimSpace(rec.APIKey) == "" {
		return
	}
	key := digestKey(rec.APIKey)
	route := sessionRoute{
		provider: normalizeProvider(rec.Provider),
		model:    strings.TrimSpace(rec.Model),
		alias:    strings.ToLower(strings.TrimSpace(rec.Alias)),
	}
	now := l.clock()

	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.entries[session]
	if !ok {
		l.makeRoom(now)
		entry = &sessionEntry{
			keys:   map[keyDigest]time.Time{},
			routes: map[sessionRoute]time.Time{},
			served: map[keyDigest]servedRecord{},
		}
		l.entries[session] = entry
	}
	entry.lastSeen = now
	entry.keys[key] = now
	trimOldest(entry.keys, sessionKeysMax)
	for k := range entry.served {
		if _, kept := entry.keys[k]; !kept {
			delete(entry.served, k)
		}
	}
	if route.provider != "" && route.model != "" {
		entry.routes[route] = now
		trimOldest(entry.routes, sessionRoutesMax)
	}

	// Only a successful request names the account that served it: a failed
	// attempt on a cooling account is followed by the fallback that served.
	authIndex := strings.TrimSpace(rec.AuthIndex)
	if rec.Failed || authIndex == "" {
		return
	}
	at := now
	if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(rec.RequestedAt)); err == nil && !t.IsZero() {
		at = t
	}
	// Records can arrive out of order; an older one never replaces a newer.
	if prev, ok := entry.served[key]; ok && prev.at.After(at) {
		return
	}
	entry.served[key] = servedRecord{authIndex: authIndex, provider: route.provider, model: route.model, at: at}
}

// makeRoom drops expired sessions, then the least recently used one, so a
// new session fits. Called with l.mu held.
func (l *sessionLedger) makeRoom(now time.Time) {
	if len(l.entries) < sessionLedgerMax {
		return
	}
	var oldest string
	var oldestAt time.Time
	for id, e := range l.entries {
		if now.Sub(e.lastSeen) > sessionLedgerTTL {
			delete(l.entries, id)
			continue
		}
		if oldest == "" || e.lastSeen.Before(oldestAt) {
			oldest, oldestAt = id, e.lastSeen
		}
	}
	if len(l.entries) >= sessionLedgerMax && oldest != "" {
		delete(l.entries, oldest)
	}
}

func trimOldest[K comparable](m map[K]time.Time, max int) {
	for len(m) > max {
		var oldest K
		var oldestAt time.Time
		first := true
		for k, at := range m {
			if first || at.Before(oldestAt) {
				oldest, oldestAt, first = k, at, false
			}
		}
		delete(m, oldest)
	}
}

// routesFor returns the routes a session used when the given client key is
// one that used it, and false otherwise: a session the caller never used is
// indistinguishable from an unknown one.
func (l *sessionLedger) routesFor(sessionID string, key keyDigest) ([]sessionRoute, bool) {
	session := bareSessionID(sessionID)
	if session == "" {
		return nil, false
	}
	now := l.clock()
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.entries[session]
	if !ok || now.Sub(entry.lastSeen) > sessionLedgerTTL {
		return nil, false
	}
	if _, owned := entry.keys[key]; !owned {
		return nil, false
	}
	routes := make([]sessionRoute, 0, len(entry.routes))
	for r := range entry.routes {
		routes = append(routes, r)
	}
	return routes, true
}

// lastServedFor returns the account that served the given client key's latest
// successful request in a session, if that is known and within the TTL.
// Another key's requests are never reported.
func (l *sessionLedger) lastServedFor(sessionID string, key keyDigest) (servedRecord, bool) {
	session := bareSessionID(sessionID)
	if session == "" {
		return servedRecord{}, false
	}
	now := l.clock()
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.entries[session]
	if !ok || now.Sub(entry.lastSeen) > sessionLedgerTTL {
		return servedRecord{}, false
	}
	served, ok := entry.served[key]
	if !ok || now.Sub(served.at) > sessionLedgerTTL {
		return servedRecord{}, false
	}
	return served, true
}
