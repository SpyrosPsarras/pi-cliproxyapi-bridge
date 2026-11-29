package main

import (
	"encoding/json"
	"testing"
)

func publishedFor(cfg pluginConfig, alias string) (publishedAlias, bool) {
	for _, a := range resolvedAliases(cfg) {
		if a.Alias == alias {
			return a, true
		}
	}
	return publishedAlias{}, false
}

// A registered model id always wins over an alias of the same name, for the
// built-in aliases and for configured ones, in routing and in publication.
func TestRegisteredModelIsNeverShadowedByAnAlias(t *testing.T) {
	withHostModels(t, append([]registeredModel{{"openrouter", "opus"}}, sampleModels...))
	if resp, ok := routeAlias(defaultConfig(), "opus"); ok {
		t.Fatalf("concrete model opus was rewritten: %+v", resp)
	}
	if a, ok := publishedFor(defaultConfig(), "opus"); ok {
		t.Fatalf("concrete model opus was published as an alias: %+v", a)
	}

	cfg := aliasConfig(t, `{"aliases":{"claude-opus-5-5":"^claude-opus-(\\d+)(?:-(\\d+))?$"}}`)
	if resp, ok := routeAlias(cfg, "claude-opus-5-5"); ok {
		t.Fatalf("configured alias shadowed a registered id: %+v", resp)
	}
	if a, ok := publishedFor(cfg, "claude-opus-5-5"); ok {
		t.Fatalf("configured alias shadowing a registered id was published: %+v", a)
	}
}

// Names owned by the decision plugin can never be configured as aliases.
func TestDecisionModelNamesCannotBeAliases(t *testing.T) {
	for _, advanced := range []string{
		`{"aliases":{"pplx-decider":"^claude-opus-(\\d+)$"}}`,
		`{"aliases":{"my-decider":"^claude-opus-(\\d+)$"},"protected_models":["My-Decider"]}`,
	} {
		raw, _ := json.Marshal(map[string]string{"advanced": advanced})
		if _, err := parseConfig(raw); err == nil {
			t.Fatalf("%s: an alias named after a protected model was accepted", advanced)
		}
	}
}

// Only the exact registered id is targeted and published: a prefixed-only
// registration must not invent a bare id the host does not serve.
func TestPrefixedOnlyRegistrationKeepsTheRegisteredID(t *testing.T) {
	withHostModels(t, []registeredModel{{"claude", "claude/claude-opus-5-5"}, {"claude", "claude-opus-4-8"}})
	resp, ok := routeAlias(defaultConfig(), "opus")
	if !ok || resp.TargetModel != "claude/claude-opus-5-5" || resp.Target != "claude" {
		t.Fatalf("route = %+v ok=%v, want the registered claude/claude-opus-5-5", resp, ok)
	}
	if a, ok := publishedFor(defaultConfig(), "opus"); !ok || a.Model != "claude/claude-opus-5-5" {
		t.Fatalf("published = %+v ok=%v", a, ok)
	}
}

// With both spellings registered the bare id is preferred.
func TestBareIDPreferredWhenBothAreRegistered(t *testing.T) {
	withHostModels(t, []registeredModel{{"claude", "claude/claude-opus-5-5"}, {"claude", "claude-opus-5-5"}})
	if resp, ok := routeAlias(defaultConfig(), "opus"); !ok || resp.TargetModel != "claude-opus-5-5" {
		t.Fatalf("route = %+v ok=%v", resp, ok)
	}
}
