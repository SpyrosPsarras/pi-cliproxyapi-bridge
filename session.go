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

// lookupSession asks the host which credential a session is bound to.
//
// The host keys bindings by provider as well as model, so the provider is
// taken from the explicit query parameter, else from the providers that
// register the model (an alias is resolved first), else "mixed". A lookup the
// host cannot answer at all reports "unsupported".
func lookupSession(cfg pluginConfig, sessionID, model, provider string) *sessionBinding {
	model = strings.TrimSpace(model)
	var providers []string
	if p := strings.ToLower(strings.TrimSpace(provider)); p != "" {
		providers = []string{p}
	} else if target, ok := resolveFamilyAlias(cfg, model); ok {
		model, providers = target.id, []string{target.provider}
	} else {
		providers = providersForModel(cfg, model)
	}
	if len(providers) == 0 {
		providers = []string{"mixed"}
	}

	best := &sessionBinding{Status: pluginapi.HostAffinityStatusUnsupported}
	for _, p := range providers {
		resp, err := affinityLookup(pluginapi.HostAffinityLookupRequest{Provider: p, Model: model, SessionID: sessionID})
		if err != nil {
			continue
		}
		if resp.Status == pluginapi.HostAffinityStatusBound {
			return &sessionBinding{Status: resp.Status, AuthIndex: resp.AuthIndex}
		}
		if statusWeight[resp.Status] > statusWeight[best.Status] {
			best = &sessionBinding{Status: resp.Status}
		}
	}
	return best
}

// providersForModel lists the providers registering a model id, in
// preference order.
func providersForModel(cfg pluginConfig, model string) []string {
	models, err := hostModels.get()
	if err != nil {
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
