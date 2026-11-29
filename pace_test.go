package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

var paceT0 = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func resetPaceStore(t *testing.T) {
	t.Helper()
	saved := paceStore
	paceStore = newPaceHistory()
	t.Cleanup(func() { paceStore = saved })
}

func fiveHourGroup(remaining float64, reset time.Time) quotaGroup {
	return quotaGroup{ID: "five-hour", RemainingFraction: remaining, ResetTime: reset.Format(time.RFC3339)}
}

// ---- 2.1 history ----

func TestPaceSamplesAccumulateAcrossRefreshes(t *testing.T) {
	h := newPaceHistory()
	reset := paceT0.Add(4 * time.Hour)
	for i := 0; i < 3; i++ {
		h.recordGroups("acc", []quotaGroup{fiveHourGroup(0.9-0.01*float64(i), reset)},
			paceT0.Add(time.Duration(i)*2*time.Minute), time.Hour)
	}
	if got := len(h.samples("acc", "five-hour")); got != 3 {
		t.Fatalf("samples = %d, want 3", got)
	}
}

func TestPaceHistoryTrimsToLookback(t *testing.T) {
	h := newPaceHistory()
	reset := paceT0.Add(5 * time.Hour)
	for i := 0; i <= 10; i++ { // one sample every 10 minutes for 100 minutes
		h.recordGroups("acc", []quotaGroup{fiveHourGroup(0.9, reset)},
			paceT0.Add(time.Duration(i)*10*time.Minute), time.Hour)
	}
	samples := h.samples("acc", "five-hour")
	if len(samples) != 7 { // 40..100 minutes inclusive
		t.Fatalf("samples = %d, want 7", len(samples))
	}
	if !samples[0].at.Equal(paceT0.Add(40 * time.Minute)) {
		t.Fatalf("oldest sample at %v, want +40m", samples[0].at)
	}
}

func TestPaceHistoryResetsWhenResetTimeMoves(t *testing.T) {
	h := newPaceHistory()
	reset := paceT0.Add(4 * time.Hour)
	h.recordGroups("acc", []quotaGroup{fiveHourGroup(0.5, reset)}, paceT0, time.Hour)
	// A 30 s shift is provider jitter, not a new window.
	h.recordGroups("acc", []quotaGroup{fiveHourGroup(0.49, reset.Add(30*time.Second))}, paceT0.Add(2*time.Minute), time.Hour)
	if got := len(h.samples("acc", "five-hour")); got != 2 {
		t.Fatalf("samples after jitter = %d, want 2", got)
	}
	h.recordGroups("acc", []quotaGroup{fiveHourGroup(0.48, reset.Add(5*time.Hour))}, paceT0.Add(4*time.Minute), time.Hour)
	samples := h.samples("acc", "five-hour")
	if len(samples) != 1 || samples[0].remaining != 0.48 {
		t.Fatalf("history after reset = %+v, want only the new sample", samples)
	}
}

func TestPaceHistoryResetsWhenRemainingRises(t *testing.T) {
	h := newPaceHistory()
	reset := paceT0.Add(4 * time.Hour)
	h.recordGroups("acc", []quotaGroup{fiveHourGroup(0.50, reset)}, paceT0, time.Hour)
	// Rounding may raise the value by a percent without a reset.
	h.recordGroups("acc", []quotaGroup{fiveHourGroup(0.51, reset)}, paceT0.Add(2*time.Minute), time.Hour)
	if got := len(h.samples("acc", "five-hour")); got != 2 {
		t.Fatalf("samples after rounding = %d, want 2", got)
	}
	h.recordGroups("acc", []quotaGroup{fiveHourGroup(1.0, reset)}, paceT0.Add(4*time.Minute), time.Hour)
	samples := h.samples("acc", "five-hour")
	if len(samples) != 1 || samples[0].remaining != 1.0 {
		t.Fatalf("history after rise = %+v, want only the new sample", samples)
	}
}

func TestPaceHistoryPrunesVanishedWindows(t *testing.T) {
	h := newPaceHistory()
	h.recordGroups("gone", []quotaGroup{fiveHourGroup(0.5, paceT0.Add(time.Hour))}, paceT0, time.Hour)
	h.recordGroups("live", []quotaGroup{fiveHourGroup(0.5, paceT0.Add(3*time.Hour))}, paceT0.Add(2*time.Hour), time.Hour)
	h.prune(paceT0.Add(2*time.Hour), time.Hour)
	if len(h.samples("gone", "five-hour")) != 0 || len(h.samples("live", "five-hour")) != 1 {
		t.Fatal("prune must drop only windows not sampled within the lookback")
	}
}

// ---- 2.2 pace ----

// linearSamples spends burnPerHour from start over the given minutes, one
// sample every step, and returns the samples with the last one at "now".
func linearSamples(start, burnPerHour float64, minutes, step int, now, reset time.Time) []paceSample {
	var out []paceSample
	begin := now.Add(-time.Duration(minutes) * time.Minute)
	for m := 0; m <= minutes; m += step {
		out = append(out, paceSample{
			at:        begin.Add(time.Duration(m) * time.Minute),
			remaining: start - burnPerHour*float64(m)/60,
			resetAt:   reset,
		})
	}
	return out
}

func TestPaceBurningTwiceTheSustainableRate(t *testing.T) {
	now := paceT0
	samples := linearSamples(0.50, 0.20, 30, 2, now, now.Add(4*time.Hour)) // ends at 0.40
	p := computePace(samples, 15*time.Minute)
	if p == nil {
		t.Fatal("no pace")
	}
	if p.Multiplier != 2.0 || p.BurnPerHour != 0.2 {
		t.Fatalf("pace = %+v, want multiplier 2.0 and burnPerHour 0.20", p)
	}
	if want := now.Add(2 * time.Hour).Format(time.RFC3339); p.ExhaustAt != want {
		t.Fatalf("exhaustAt = %q, want %q", p.ExhaustAt, want)
	}
	if p.SampleMinutes != 30 {
		t.Fatalf("sampleMinutes = %d, want 30", p.SampleMinutes)
	}
}

func TestPaceNoConsumption(t *testing.T) {
	samples := linearSamples(0.70, 0, 30, 5, paceT0, paceT0.Add(time.Hour))
	p := computePace(samples, 15*time.Minute)
	if p == nil || p.Multiplier != 0 || p.BurnPerHour != 0 || p.ExhaustAt != "" {
		t.Fatalf("pace = %+v, want multiplier 0 and no exhaustAt", p)
	}
	raw, _ := json.Marshal(p)
	if strings.Contains(string(raw), "exhaustAt") {
		t.Fatalf("exhaustAt must be absent: %s", raw)
	}
}

func TestPaceExhaustedWindow(t *testing.T) {
	samples := linearSamples(0.10, 0.20, 30, 5, paceT0, paceT0.Add(time.Hour)) // ends at 0.0
	p := computePace(samples, 15*time.Minute)
	if p == nil || p.Multiplier != 0 || p.ExhaustAt != "" || p.BurnPerHour != 0.2 {
		t.Fatalf("pace = %+v, want multiplier 0, burn 0.2, no exhaustAt", p)
	}
}

func TestPaceTooLittleHistory(t *testing.T) {
	reset := paceT0.Add(time.Hour)
	if p := computePace(linearSamples(0.9, 0.1, 10, 2, paceT0, reset), 15*time.Minute); p != nil {
		t.Fatalf("10 minutes of history produced %+v", p)
	}
	twoSamples := linearSamples(0.9, 0.1, 30, 30, paceT0, reset)
	if p := computePace(twoSamples, 15*time.Minute); p != nil {
		t.Fatalf("2 samples produced %+v", p)
	}
	if p := computePace(linearSamples(0.9, 0.1, 30, 5, paceT0, time.Time{}), 15*time.Minute); p != nil {
		t.Fatalf("unknown reset time produced %+v", p)
	}
}

// Rounded readings must not swing the estimate the way a two-point
// difference would.
func TestPaceSlopeSmoothsRounding(t *testing.T) {
	reset := paceT0.Add(4 * time.Hour)
	var samples []paceSample
	for i, r := range []float64{0.50, 0.50, 0.49, 0.48, 0.48, 0.47, 0.46} {
		samples = append(samples, paceSample{at: paceT0.Add(time.Duration(i*5-30) * time.Minute), remaining: r, resetAt: reset})
	}
	p := computePace(samples, 15*time.Minute)
	if p == nil || p.BurnPerHour < 0.07 || p.BurnPerHour > 0.09 {
		t.Fatalf("pace = %+v, want burnPerHour about 0.08", p)
	}
}

// ---- 2.3 usage document ----

func xaiPaceBody(usedPercent float64, end time.Time) string {
	return fmt.Sprintf(`{"config":{"creditUsagePercent":%g,"currentPeriod":{"type":"USAGE_PERIOD_TYPE_WEEKLY","end":%q}}}`,
		usedPercent, end.UTC().Format(time.RFC3339))
}

// usageServer fakes the management API for one xAI account and counts the
// upstream quota reads.
func usageServer(t *testing.T, body string) (pluginConfig, *fakeManagement) {
	t.Helper()
	fake := newFakeManagement(t, http.StatusOK, body)
	mux := http.NewServeMux()
	mux.HandleFunc("/v0/management/auth-files", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(authFilesResponse{Files: []authFile{{AuthIndex: "xai-1", Provider: "xai"}}})
	})
	mux.Handle("/v0/management/api-call", fake.server.Config.Handler)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	cfg := fake.config(t, "")
	cfg.advanced.ManagementURL = server.URL + "/v0/management"

	savedCache := usageCache
	usageCache = newTTLCache()
	t.Cleanup(func() { usageCache = savedCache })
	return cfg, fake
}

func serveUsage(t *testing.T, cfg pluginConfig, query url.Values, contract int) []byte {
	t.Helper()
	raw, err := handleUsage(cfg, authenticatedClient{KeyHint: "k", Permissions: []string{permissionUsage}}, query, contract)
	if err != nil {
		t.Fatalf("handleUsage: %v", err)
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("envelope: %v %s", err, raw)
	}
	var resp pluginapi.ManagementResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatalf("management response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, resp.Body)
	}
	return resp.Body
}

func TestUsagePaceIsV2OnlyAndV1IsByteIdentical(t *testing.T) {
	resetPaceStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	reset := now.Add(4 * time.Hour)
	cfg, _ := usageServer(t, xaiPaceBody(60, reset)) // 0.40 remaining

	// Thirty minutes of history spending 0.20 per hour before this refresh.
	for _, m := range []int{30, 20, 10} {
		paceStore.recordGroups("xai-1", []quotaGroup{{ID: "seven-day", RemainingFraction: 0.40 + 0.20*float64(m)/60,
			ResetTime: reset.Format(time.RFC3339)}}, now.Add(-time.Duration(m)*time.Minute), time.Hour)
	}

	v1WithHistory := serveUsage(t, cfg, url.Values{}, contractV1)
	cached, _, ok := usageCache.get("usage")
	if !ok {
		t.Fatal("usage was not cached")
	}
	if !bytes.Equal(v1WithHistory, cached) {
		t.Fatalf("v1 differs from the cached document:\n got %s\nwant %s", v1WithHistory, cached)
	}
	if bytes.Contains(v1WithHistory, []byte("pace")) {
		t.Fatalf("v1 must not carry pace: %s", v1WithHistory)
	}

	var doc usageDocument
	if err := json.Unmarshal(serveUsage(t, cfg, url.Values{}, contractLatest), &doc); err != nil {
		t.Fatal(err)
	}
	p := doc.Accounts[0].Groups[0].Pace
	if p == nil || p.Multiplier < 1.9 || p.Multiplier > 2.1 || p.SampleMinutes < 29 {
		t.Fatalf("v2 pace = %+v, want about 2.0x over 30 minutes", p)
	}

	paceStore = newPaceHistory()
	v1WithoutHistory := serveUsage(t, cfg, url.Values{}, contractV1)
	if !bytes.Equal(v1WithHistory, v1WithoutHistory) {
		t.Fatalf("v1 depends on history:\n with %s\n without %s", v1WithHistory, v1WithoutHistory)
	}
}

func TestBuildUsageRecordsSamples(t *testing.T) {
	resetPaceStore(t)
	cfg, _ := usageServer(t, xaiPaceBody(10, time.Now().Add(48*time.Hour)))
	serveUsage(t, cfg, url.Values{}, contractV1)
	if got := len(paceStore.samples("xai-1", "seven-day")); got != 1 {
		t.Fatalf("samples = %d, want 1 per upstream refresh", got)
	}
	serveUsage(t, cfg, url.Values{}, contractV1) // served from cache: no new sample
	if got := len(paceStore.samples("xai-1", "seven-day")); got != 1 {
		t.Fatalf("samples = %d after a cached read, want 1", got)
	}
}

// ---- 2.4 config ----

func TestPaceConfigDefaultsAndOverrides(t *testing.T) {
	cfg, err := parseConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.paceLookback() != time.Hour || cfg.paceMinSpan() != 15*time.Minute {
		t.Fatalf("defaults = %v / %v, want 60m / 15m", cfg.paceLookback(), cfg.paceMinSpan())
	}
	cfg, err = parseConfig([]byte(`advanced: '{"pace_lookback_minutes": 90, "pace_min_minutes": 20}'`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.paceLookback() != 90*time.Minute || cfg.paceMinSpan() != 20*time.Minute {
		t.Fatalf("overrides = %v / %v", cfg.paceLookback(), cfg.paceMinSpan())
	}
	cfg, err = parseConfig([]byte(`advanced: '{"pace_lookback_minutes": 10, "pace_min_minutes": 30}'`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.paceMinSpan() != 10*time.Minute {
		t.Fatalf("min %v must be clamped to the lookback", cfg.paceMinSpan())
	}
}
