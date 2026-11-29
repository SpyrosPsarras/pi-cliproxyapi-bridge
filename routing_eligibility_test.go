package main

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"
)

// Review 2, finding 3: the management list reports an active credential
// cooldown as unavailable=true together with its deadline (v8.1.8
// reconcileAuthFileCooldownState). Once the deadline passes the host can
// select the account again, so the routing view must too, even from the
// same cached snapshot. Unavailable without a deadline is a persistent
// state and stays excluded.
func TestRoutingCooldownExpiresAtItsDeadline(t *testing.T) {
	resetPaceStore(t)
	deadline := time.Now().Add(10 * time.Minute).UTC()
	cfg := generationServer(t, fmt.Sprintf(`{"files":[
		{"auth_index":"xai-1","id":"one.json","provider":"xai","priority":100,
		 "status":"error","unavailable":true,"next_retry_after":%q},
		{"auth_index":"xai-2","id":"two.json","provider":"xai","priority":50},
		{"auth_index":"xai-3","id":"three.json","provider":"xai","priority":200,
		 "status":"error","unavailable":true,"status_message":"unauthorized (refresh token invalid)"}]}`,
		deadline.Format(time.RFC3339Nano)))
	built, err := buildUsage(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}

	during := built
	during.Accounts = append([]usageAccount(nil), built.Accounts...)
	attachRouting(&during, built.routing, deadline.Add(-time.Minute), "")
	if got := activeOf(t, during); got != "xai-2" {
		t.Fatalf("during the cooldown active = %q, want xai-2", got)
	}

	after := built
	after.Accounts = append([]usageAccount(nil), built.Accounts...)
	attachRouting(&after, built.routing, deadline.Add(time.Second), "")
	if got := activeOf(t, after); got != "xai-1" {
		t.Fatalf("after the deadline active = %q, want xai-1", got)
	}
}

// Review 2, finding 3: the host only selects credentials that register the
// requested model. A high-priority codex account without the model leaves
// the lower tier active for it, while a provider that does not serve the
// model at all keeps its provider-level estimate.
func TestRoutingTierIsScopedToTheRequestedModel(t *testing.T) {
	accounts := []usageAccount{codexAccount("A"), codexAccount("B"), codexAccount("C"),
		{Provider: "xai", AuthIndex: "X", Status: "active", Supported: true}}
	inputs := map[string]routingInput{
		"A": {provider: "codex", priority: 100, weight: 1},
		"B": {provider: "codex", priority: 50, weight: 1},
		"C": {provider: "codex", priority: 50, weight: 1},
		"X": {provider: "xai", priority: 0, weight: 1},
	}
	models := map[string][]string{
		"A": {"gpt-6.1-sol"},
		"B": {"gpt-6.1-sol", "gpt-6.2-terra"},
		"C": {"codex/gpt-6.2-terra"}, // a prefixed id only: not a bare gpt-6.2-terra
		"X": {"grok-5"},
	}
	route := func(model string, models map[string][]string) *usageDocument {
		doc, snap := routingDoc(routingRoundRobin, append([]usageAccount(nil), accounts...), inputs)
		snap.models = models
		attachRouting(doc, snap, time.Now(), model)
		return doc
	}

	doc := route("gpt-6.2-terra(high)", models) // thinking suffix ignored, like the host
	for id, want := range map[string]accountRouting{"A": {}, "B": {Active: true, Share: 1}, "C": {}, "X": {Active: true, Share: 1}} {
		if got := routingOf(t, doc, id); got != want {
			t.Fatalf("gpt-6.2-terra: %s = %+v, want %+v", id, got, want)
		}
	}
	if got := routingOf(t, route("gpt-6.1-sol", models), "A"); !got.Active || got.Share != 1 {
		t.Fatalf("gpt-6.1-sol: A = %+v, want the only active", got)
	}
	// No model, or no registrations: the provider-level estimate.
	for name, doc := range map[string]*usageDocument{"no model": route("", models), "no registrations": route("gpt-6.2-terra", nil)} {
		if got := routingOf(t, doc, "A"); !got.Active || got.Share != 1 {
			t.Fatalf("%s: A = %+v, want active", name, got)
		}
	}
}

// Review 3, finding 2: the host compares the full registered id with the
// requested one (ClientSupportsModel), so a credential registered only as
// "codex/M" does not serve a bare request for "M", and one registered only
// as "M" does not serve "codex/M", whatever their priorities.
func TestRoutingPrefixedRegistrationIsNotTheBareModel(t *testing.T) {
	accounts := []usageAccount{codexAccount("HI"), codexAccount("LO")}
	inputs := map[string]routingInput{
		"HI": {provider: "codex", priority: 100, weight: 1},
		"LO": {provider: "codex", priority: 10, weight: 1},
	}
	models := map[string][]string{
		"HI": {"codex/gpt-6.2-terra"},
		"LO": {"gpt-6.2-terra"},
	}
	route := func(model string) *usageDocument {
		doc, snap := routingDoc(routingRoundRobin, append([]usageAccount(nil), accounts...), inputs)
		snap.models = models
		attachRouting(doc, snap, time.Now(), model)
		return doc
	}
	if got := activeOf(t, *route("gpt-6.2-terra")); got != "LO" {
		t.Fatalf("bare request active = %q, want LO", got)
	}
	if got := activeOf(t, *route("CODEX/gpt-6.2-terra")); got != "HI" {
		t.Fatalf("prefixed request active = %q, want HI", got)
	}
}

// The usage endpoint scopes the tier to the requested model, alias
// resolved, and the registrations come from the refresh that built the body.
func TestUsageRoutingFollowsTheRequestedModel(t *testing.T) {
	resetPaceStore(t)
	withHostModels(t, []registeredModel{{"xai", "grok-5"}, {"xai", "grok-5-mini"}})
	saved := authModelsFetcher
	authModelsFetcher = func() (map[string][]string, error) {
		return map[string][]string{"xai-1": {"grok-5"}, "xai-2": {"grok-5", "grok-5-mini"}}, nil
	}
	t.Cleanup(func() { authModelsFetcher = saved })
	cfg := generationServer(t, `{"files":[
		{"auth_index":"xai-1","id":"one.json","provider":"xai","priority":100},
		{"auth_index":"xai-2","id":"two.json","provider":"xai","priority":50}]}`)
	st := newPluginState(cfg, nil)

	serve := func(model string) string {
		raw, err := handleUsage(st, testClient("k"), url.Values{"model": {model}}, contractLatest)
		return activeOf(t, decodeUsage(t, raw, err))
	}
	if got := serve("grok-5-mini"); got != "xai-2" {
		t.Fatalf("grok-5-mini active = %q, want xai-2", got)
	}
	if got := serve("grok-5"); got != "xai-1" {
		t.Fatalf("grok-5 active = %q, want xai-1", got)
	}
}
