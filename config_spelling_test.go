package main

import (
	"encoding/json"
	"testing"
	"time"
)

func parseAdvanced(t *testing.T, advanced string) (pluginConfig, error) {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"advanced": advanced})
	if err != nil {
		t.Fatal(err)
	}
	return parseConfig(raw)
}

// Finding 11: the spellings in the approved artifacts are honoured, not
// silently ignored.
func TestAdvancedAcceptsTheSpecifiedCamelCaseKeys(t *testing.T) {
	cfg, err := parseAdvanced(t, `{"paceLookbackMinutes":90,"paceMinMinutes":20,"providerPreference":["codex","claude"],"protectedModels":["my-decider"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.paceLookback() != 90*time.Minute || cfg.paceMinSpan() != 20*time.Minute {
		t.Fatalf("pace = %v/%v, want 90m/20m", cfg.paceLookback(), cfg.paceMinSpan())
	}
	if p := cfg.advanced.ProviderPreference; len(p) != 2 || p[0] != "codex" {
		t.Fatalf("providerPreference = %v", p)
	}
	if _, err := parseAdvanced(t, `{"aliases":{"my-decider":"^x$"},"protectedModels":["my-decider"]}`); err == nil {
		t.Fatal("protectedModels was ignored")
	}
}

// Both spellings of one key must agree; a conflict is a config error rather
// than a silent pick.
func TestAdvancedRejectsConflictingSpellings(t *testing.T) {
	if _, err := parseAdvanced(t, `{"pace_min_minutes":10,"paceMinMinutes":20}`); err == nil {
		t.Fatal("conflicting spellings were accepted")
	}
	if _, err := parseAdvanced(t, `{"provider_preference":["codex"],"providerPreference":["codex"]}`); err != nil {
		t.Fatalf("agreeing spellings rejected: %v", err)
	}
}

// Minute and second values are bounded before they become durations, so an
// enormous value cannot overflow into a negative one.
func TestAdvancedDurationsAreBounded(t *testing.T) {
	cfg, err := parseAdvanced(t, `{"pace_lookback_minutes":9223372036854775807,"pace_min_minutes":9223372036854775807,"usage_ttl_seconds":9223372036854775807,"capabilities_ttl_seconds":9223372036854775807}`)
	if err != nil {
		t.Fatal(err)
	}
	for name, d := range map[string]time.Duration{
		"lookback": cfg.paceLookback(), "min": cfg.paceMinSpan(),
		"usage ttl":        time.Duration(cfg.advanced.UsageTTLSeconds) * time.Second,
		"capabilities ttl": time.Duration(cfg.advanced.CapabilitiesTTLSeconds) * time.Second,
	} {
		if d <= 0 || d > 31*24*time.Hour {
			t.Fatalf("%s = %v, want a bounded positive duration", name, d)
		}
	}
}
