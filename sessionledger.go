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
//
// Ownership is per client key and per exact session identity the host
// reported: a key may see a binding only for an identity that same key was
// served under within the TTL. Another key's traffic never extends it, and
// an identity in another namespace with the same suffix ("codex:X" versus
// "claude:X") is a different session.

const (
	// sessionLedgerTTL is how long a key keeps access to a session after its
	// own last served request in it.
	sessionLedgerTTL = 24 * time.Hour
	// sessionLedgerMax bounds the sessions remembered; the least recently
	// used is forgotten first.
	sessionLedgerMax = 4096
	// sessionKeysMax, sessionIdentitiesMax and sessionRoutesMax bound one
	// session's entry: keys per session, identities per key, routes per
	// identity.
	sessionKeysMax       = 4
	sessionIdentitiesMax = 4
	sessionRoutesMax     = 8
)

// sessionPrefixes are the identity prefixes the host may put in front of a
// session id (sdk/cliproxy/session.CandidateSessionPrefixes in v8.1.8). An
// id carrying one names exactly that identity; a bare id is the host's
// convenience form for any of them.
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

// sessionObservation is one key's use of one exact session identity.
type sessionObservation struct {
	lastSeen time.Time
	routes   map[sessionRoute]time.Time
}

// sessionEntry holds every identity that reduces to one bare session id,
// per client key. lastSeen only orders eviction; it grants nothing.
type sessionEntry struct {
	seen     map[keyDigest]map[string]*sessionObservation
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
// session prove nothing and are ignored, and so are failed ones: a request
// that was not served did not use the session.
func (l *sessionLedger) observe(rec usageRecord) {
	identity := strings.TrimSpace(rec.SessionID)
	session := bareSessionID(identity)
	if rec.Failed || session == "" || strings.TrimSpace(rec.APIKey) == "" {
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
		entry = &sessionEntry{seen: map[keyDigest]map[string]*sessionObservation{}}
		l.entries[session] = entry
	}
	entry.lastSeen = now
	entry.pruneExpired(now)

	byIdentity, ok := entry.seen[key]
	if !ok {
		byIdentity = map[string]*sessionObservation{}
		entry.seen[key] = byIdentity
	}
	obs, ok := byIdentity[identity]
	if !ok {
		obs = &sessionObservation{routes: map[sessionRoute]time.Time{}}
		byIdentity[identity] = obs
	}
	obs.lastSeen = now
	if route.provider != "" && route.model != "" {
		obs.routes[route] = now
		trimOldest(obs.routes, sessionRoutesMax)
	}
	trimOldestBy(byIdentity, sessionIdentitiesMax, func(o *sessionObservation) time.Time { return o.lastSeen })
	trimOldestBy(entry.seen, sessionKeysMax, latestObservation)
}

// pruneExpired drops observations past the TTL, and keys left with none.
func (e *sessionEntry) pruneExpired(now time.Time) {
	for key, byIdentity := range e.seen {
		for id, obs := range byIdentity {
			if now.Sub(obs.lastSeen) > sessionLedgerTTL {
				delete(byIdentity, id)
			}
		}
		if len(byIdentity) == 0 {
			delete(e.seen, key)
		}
	}
}

func latestObservation(byIdentity map[string]*sessionObservation) time.Time {
	var latest time.Time
	for _, obs := range byIdentity {
		if obs.lastSeen.After(latest) {
			latest = obs.lastSeen
		}
	}
	return latest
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
	trimOldestBy(m, max, func(at time.Time) time.Time { return at })
}

func trimOldestBy[K comparable, V any](m map[K]V, max int, at func(V) time.Time) {
	for len(m) > max {
		var oldest K
		var oldestAt time.Time
		first := true
		for k, v := range m {
			if t := at(v); first || t.Before(oldestAt) {
				oldest, oldestAt, first = k, t, false
			}
		}
		delete(m, oldest)
	}
}

// sessionFor resolves the session id a client asked about to the exact
// identity the given key was served under, with the routes it was served
// by. An id with a host prefix must match an observed identity exactly; a
// bare id selects the key's one unexpired identity that reduces to it, and
// selects nothing when there are several. A session the caller has not used
// within the TTL is indistinguishable from an unknown one.
func (l *sessionLedger) sessionFor(sessionID string, key keyDigest) (string, []sessionRoute, bool) {
	requested := strings.TrimSpace(sessionID)
	session := bareSessionID(requested)
	if session == "" {
		return "", nil, false
	}
	exact := requested != session
	now := l.clock()

	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.entries[session]
	if !ok {
		return "", nil, false
	}
	var identity string
	var match *sessionObservation
	for id, obs := range entry.seen[key] {
		if now.Sub(obs.lastSeen) > sessionLedgerTTL || (exact && id != requested) {
			continue
		}
		if match != nil {
			return "", nil, false
		}
		identity, match = id, obs
	}
	if match == nil {
		return "", nil, false
	}
	routes := make([]sessionRoute, 0, len(match.routes))
	for r := range match.routes {
		routes = append(routes, r)
	}
	return identity, routes, true
}
