package main

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// The routing view tells a client which account new requests go to, so it
// can show that account's quota instead of the fullest one. It mirrors the
// host selector (sdk/cliproxy/auth/selector.go in v8.1.8): per provider only
// the highest priority tier of available credentials is eligible, and the
// strategy spreads requests across that tier.
//
// Priority, weight, credential id and cooldown deadline come from the
// management auth-files list on each upstream refresh, and the strategy from
// the management routing/strategy endpoint. Nothing here runs on the request
// routing path: the view is computed when a contract v2 usage document is
// served.

const (
	routingRoundRobin         = "round-robin"
	routingWeightedRoundRobin = "weighted-round-robin"
	routingFillFirst          = "fill-first"
)

// normalizeRoutingStrategy mirrors the host's spelling rules; anything the
// host would not recognise is its default, round-robin.
func normalizeRoutingStrategy(strategy string) string {
	switch strings.ToLower(strings.TrimSpace(strategy)) {
	case "weighted-round-robin", "weightedroundrobin", "wrr":
		return routingWeightedRoundRobin
	case "fill-first", "fillfirst", "ff":
		return routingFillFirst
	default:
		return routingRoundRobin
	}
}

// accountRouting is an account's place in its provider's rotation.
type accountRouting struct {
	// Active is true for the accounts new requests can go to: the available
	// accounts of the highest priority.
	Active bool `json:"active"`
	// Share is the expected fraction of new requests the account receives.
	Share float64 `json:"share"`
}

// documentRouting describes the host's routing configuration.
type documentRouting struct {
	Strategy string `json:"strategy"`
}

// routingInput is what the auth-files list says about one credential.
type routingInput struct {
	id             string
	provider       string
	priority       int64
	weight         int64
	nextRetryAfter time.Time
}

// routingSnapshot is one refresh's view of every credential.
type routingSnapshot struct {
	strategy string
	inputs   map[string]routingInput
}

// routingStore keeps the snapshot of the latest successful refresh. The
// cached usage document is replaced by the same refresh, so the two agree.
type routingStore struct {
	mu   sync.Mutex
	snap routingSnapshot
}

var routingState = &routingStore{snap: routingSnapshot{strategy: routingRoundRobin}}

func (s *routingStore) set(snap routingSnapshot) {
	s.mu.Lock()
	s.snap = snap
	s.mu.Unlock()
}

func (s *routingStore) get() routingSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snap
}

// routingInputFor reads the routing fields of one auth file. Priority is 0
// and weight 1 when unset, as in the host; a negative weight counts as 0.
func routingInputFor(file authFile) routingInput {
	weight := file.Weight.intOr(1)
	if weight < 0 {
		weight = 0
	}
	provider := strings.ToLower(strings.TrimSpace(file.Provider))
	if provider == "" {
		provider = strings.ToLower(strings.TrimSpace(file.Type))
	}
	return routingInput{
		id:             strings.TrimSpace(file.ID),
		provider:       provider,
		priority:       file.Priority.intOr(0),
		weight:         weight,
		nextRetryAfter: parseResetTime(file.NextRetryAfter),
	}
}

// attachRouting sets priority, weight and routing on every account and the
// strategy on the document. Only contract v2 calls this.
func attachRouting(doc *usageDocument, snap routingSnapshot, now time.Time) {
	strategy := snap.strategy
	if strategy == "" {
		strategy = routingRoundRobin
	}
	doc.Routing = &documentRouting{Strategy: strategy}

	type member struct {
		index int
		in    routingInput
	}
	byProvider := map[string][]member{}
	var order []string
	for i := range doc.Accounts {
		account := &doc.Accounts[i]
		in, ok := snap.inputs[account.AuthIndex]
		if !ok {
			in = routingInput{weight: 1}
		}
		if in.provider == "" {
			in.provider = account.Provider
		}
		priority, weight := int(in.priority), in.weight
		account.Priority = &priority
		account.Weight = &weight
		account.Routing = &accountRouting{}

		if !routingAvailable(account, in, strategy, now) {
			continue
		}
		if _, seen := byProvider[in.provider]; !seen {
			order = append(order, in.provider)
		}
		byProvider[in.provider] = append(byProvider[in.provider], member{index: i, in: in})
	}

	for _, provider := range order {
		members := byProvider[provider]
		top := members[0].in.priority
		for _, m := range members[1:] {
			if m.in.priority > top {
				top = m.in.priority
			}
		}
		var tier []member
		for _, m := range members {
			if m.in.priority == top {
				tier = append(tier, m)
			}
		}

		switch strategy {
		case routingFillFirst:
			// The host takes the first candidate ordered by credential id.
			sort.SliceStable(tier, func(a, b int) bool {
				return routingOrderKey(doc, tier[a].index, tier[a].in) < routingOrderKey(doc, tier[b].index, tier[b].in)
			})
			for n, m := range tier {
				share := 0.0
				if n == 0 {
					share = 1
				}
				doc.Accounts[m.index].Routing = &accountRouting{Active: true, Share: share}
			}
		case routingWeightedRoundRobin:
			var total int64
			for _, m := range tier {
				total += m.in.weight
			}
			for _, m := range tier {
				doc.Accounts[m.index].Routing = &accountRouting{Active: true, Share: roundTo(float64(m.in.weight)/float64(total), 4)}
			}
		default:
			for _, m := range tier {
				doc.Accounts[m.index].Routing = &accountRouting{Active: true, Share: roundTo(1/float64(len(tier)), 4)}
			}
		}
	}
}

// routingAvailable reports whether the host could pick the account for a new
// request: enabled, not unavailable, not cooling down and, under
// weighted-round-robin, with a positive weight.
func routingAvailable(account *usageAccount, in routingInput, strategy string, now time.Time) bool {
	if account.Disabled || account.Unavailable || account.Status == "disabled" {
		return false
	}
	if in.nextRetryAfter.After(now) {
		return false
	}
	if strategy == routingWeightedRoundRobin && in.weight <= 0 {
		return false
	}
	return true
}

// routingOrderKey is the host's fill-first order: the credential id, or the
// auth index when the list carries no id.
func routingOrderKey(doc *usageDocument, index int, in routingInput) string {
	if in.id != "" {
		return in.id
	}
	return doc.Accounts[index].AuthIndex
}
