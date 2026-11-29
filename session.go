package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// sessionBinding reports which account a client session currently draws
// from, so the client can show the quota it is actually spending.
type sessionBinding struct {
	// Status is the host's outcome: bound, unbound, ambiguous or unsupported.
	Status string `json:"status"`
	// AuthIndex matches an account's authIndex in the same document when bound.
	AuthIndex string `json:"authIndex,omitempty"`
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
// Only a client key the session ledger has seen being served under the
// session within the TTL gets an answer, and the host is asked about the
// exact identity that key used, never another namespace with the same
// suffix. For any other caller the session is "unbound" and the host is not
// asked, so a session id alone discloses nothing. An observed identity
// without a known prefix is "unbound" too: the host searches a bare id
// across every prefix and does not say which one matched, so its answer
// could name a namespace this key never used.
//
// The host keys bindings by provider and model. The model is the routed one:
// an alias is resolved whether or not a provider was given, and the routes
// the ledger saw serve the session are added. An explicit provider narrows
// the lookup to that provider. Every candidate is asked, and the session is
// "bound" only to one distinct account and only when no other candidate's
// answer could hide a different one (see mergeAffinity): different accounts
// on different providers are "ambiguous", since provider preference says
// nothing about which one this session used.
func lookupSession(cfg pluginConfig, client authenticatedClient, sessionID, model, provider string) *sessionBinding {
	identity, routes, owned := sessions.sessionFor(sessionID, client.key)
	if !owned || bareSessionID(identity) == identity {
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

	answers := make([]affinityAnswerOf, 0, len(targets))
	for _, t := range targets {
		resp, err := affinityLookup(pluginapi.HostAffinityLookupRequest{Provider: t.provider, Model: t.model, SessionID: identity})
		answers = append(answers, affinityAnswerOf{resp: resp, err: err})
	}
	return mergeAffinity(answers)
}

// affinityAnswerOf is one candidate's host answer.
type affinityAnswerOf struct {
	resp pluginapi.HostAffinityLookupResponse
	err  error
}

// mergeAffinity combines the candidates' answers conservatively, because a
// client trusts "bound" over every other hint:
//
//   - any explicit host ambiguity, or bound answers naming different
//     accounts, is "ambiguous";
//   - one account is "bound" only if every other candidate answered unbound
//     or named the same account; a failed, unsupported or unrecognised answer
//     could hide another account, so the result is then "unsupported";
//   - with no bound answer, ambiguous beats unbound beats unsupported.
func mergeAffinity(answers []affinityAnswerOf) *sessionBinding {
	bound := map[string]bool{}
	var authIndex string
	incomplete := false
	best := pluginapi.HostAffinityStatusUnsupported
	for _, a := range answers {
		status := a.resp.Status
		switch {
		case a.err != nil:
			incomplete = true
			continue
		case status == pluginapi.HostAffinityStatusBound && a.resp.AuthIndex != "":
			bound[a.resp.AuthIndex] = true
			authIndex = a.resp.AuthIndex
			continue
		case status == pluginapi.HostAffinityStatusAmbiguous:
			return &sessionBinding{Status: pluginapi.HostAffinityStatusAmbiguous}
		case status != pluginapi.HostAffinityStatusUnbound:
			// Unsupported, unknown, or bound without an account.
			incomplete = true
		}
		if statusWeight[status] > statusWeight[best] {
			best = status
		}
	}
	switch {
	case len(bound) > 1:
		return &sessionBinding{Status: pluginapi.HostAffinityStatusAmbiguous}
	case len(bound) == 1 && incomplete:
		return &sessionBinding{Status: pluginapi.HostAffinityStatusUnsupported}
	case len(bound) == 1:
		return &sessionBinding{Status: pluginapi.HostAffinityStatusBound, AuthIndex: authIndex}
	default:
		return &sessionBinding{Status: best}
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
