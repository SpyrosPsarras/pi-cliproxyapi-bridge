package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// sessionBinding reports which account a client session currently draws
// from, so the client can show the quota it is actually spending.
type sessionBinding struct {
	// Status is the host's outcome: bound, unbound, ambiguous or unsupported.
	// Omitted only when the request named a session but no model, so no
	// lookup was made and only LastServed is reported.
	Status string `json:"status,omitempty"`
	// AuthIndex matches an account's authIndex in the same document when bound.
	AuthIndex string `json:"authIndex,omitempty"`
	// LastServed is the account that served this client key's latest
	// successful request in the session, from the host's usage records.
	LastServed *lastServed `json:"lastServed,omitempty"`
}

// lastServed is where the session's latest request actually went, which can
// differ from the binding after a fallback.
type lastServed struct {
	AuthIndex string `json:"authIndex"`
	Provider  string `json:"provider"`
	// At is the request time (RFC 3339).
	At string `json:"at"`
}

// attachLastServed adds the session's last-served account for the client key
// asking, creating the binding when no lookup was made.
func attachLastServed(binding *sessionBinding, client authenticatedClient, sessionID string) *sessionBinding {
	served, ok := sessions.lastServedFor(sessionID, client.key)
	if !ok {
		return binding
	}
	if binding == nil {
		binding = &sessionBinding{}
	}
	binding.LastServed = &lastServed{
		AuthIndex: served.authIndex,
		Provider:  served.provider,
		At:        served.at.UTC().Format(time.RFC3339),
	}
	return binding
}

// affinityLookup is the host.affinity.lookup callback; tests replace it.
var affinityLookup = hostAffinityLookup

func hostAffinityLookup(req pluginapi.HostAffinityLookupRequest) (pluginapi.HostAffinityLookupResponse, error) {
	raw, err := callHost(pluginabi.MethodHostAffinityLookup, req)
	if err != nil {
		return pluginapi.HostAffinityLookupResponse{}, err
	}
	var resp pluginapi.HostAffinityLookupResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return pluginapi.HostAffinityLookupResponse{}, fmt.Errorf("decode host.affinity.lookup: %w", err)
	}
	return resp, nil
}

// statusWeight orders the non-bound outcomes by how much they tell the client.
var statusWeight = map[string]int{
	pluginapi.HostAffinityStatusAmbiguous:   3,
	pluginapi.HostAffinityStatusUnbound:     2,
	pluginapi.HostAffinityStatusUnsupported: 1,
}

type affinityTarget struct {
	provider string
	model    string
}

// lookupSession reports which credential a session is bound to, for the
// client asking.
//
// Only a client key the session ledger has seen using the session gets an
// answer; for any other caller the session is "unbound" and the host is not
// asked, so a session id alone discloses nothing.
//
// The host keys bindings by provider and model. The model is the routed one:
// an alias is resolved whether or not a provider was given, and the routes
// the ledger saw serve the session are added. An explicit provider narrows
// the lookup to that provider. Every candidate is asked, and the session is
// "bound" only to one distinct account: different accounts on different
// providers are "ambiguous", since provider preference says nothing about
// which one this session used. A lookup the host cannot answer at all is
// "unsupported".
func lookupSession(cfg pluginConfig, client authenticatedClient, sessionID, model, provider string) *sessionBinding {
	routes, owned := sessions.routesFor(sessionID, client.key)
	if !owned {
		return &sessionBinding{Status: pluginapi.HostAffinityStatusUnbound}
	}

	model = strings.TrimSpace(model)
	explicit := strings.ToLower(strings.TrimSpace(provider))
	routed := model
	if target, ok := resolveFamilyAlias(cfg, model); ok {
		routed = target.id
	}

	var targets []affinityTarget
	seen := map[affinityTarget]bool{}
	add := func(p, m string) {
		t := affinityTarget{provider: p, model: m}
		if p == "" || m == "" || seen[t] || (explicit != "" && p != explicit) {
			return
		}
		seen[t] = true
		targets = append(targets, t)
	}
	for _, r := range routes {
		if strings.EqualFold(r.model, routed) || strings.EqualFold(r.model, model) || strings.EqualFold(r.alias, model) {
			add(r.provider, r.model)
		}
	}
	if explicit != "" {
		add(explicit, routed)
	} else {
		for _, p := range providersForModel(cfg, routed) {
			add(p, routed)
		}
	}
	if len(targets) == 0 && explicit == "" {
		add("mixed", routed)
	}

	bound := map[string]bool{}
	var authIndex string
	best := &sessionBinding{Status: pluginapi.HostAffinityStatusUnsupported}
	for _, t := range targets {
		resp, err := affinityLookup(pluginapi.HostAffinityLookupRequest{Provider: t.provider, Model: t.model, SessionID: sessionID})
		if err != nil {
			continue
		}
		if resp.Status == pluginapi.HostAffinityStatusBound && resp.AuthIndex != "" {
			if !bound[resp.AuthIndex] {
				bound[resp.AuthIndex] = true
				authIndex = resp.AuthIndex
			}
			continue
		}
		if statusWeight[resp.Status] > statusWeight[best.Status] {
			best = &sessionBinding{Status: resp.Status}
		}
	}
	switch len(bound) {
	case 0:
		return best
	case 1:
		return &sessionBinding{Status: pluginapi.HostAffinityStatusBound, AuthIndex: authIndex}
	default:
		return &sessionBinding{Status: pluginapi.HostAffinityStatusAmbiguous}
	}
}

// providersForModel lists the providers registering a model id, in
// preference order.
func providersForModel(cfg pluginConfig, model string) []string {
	models, ok := hostModels.get()
	if !ok {
		return nil
	}
	var out []string
	for _, m := range models {
		if strings.EqualFold(m.id, model) {
			out = append(out, m.provider)
		}
	}
	pref := cfg.advanced.ProviderPreference
	for i := 1; i < len(out); i++ { // insertion sort: the list is tiny
		for j := i; j > 0 && providerRank(out[j], pref) < providerRank(out[j-1], pref); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
