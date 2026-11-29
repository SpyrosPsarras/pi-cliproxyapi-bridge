package main

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// affinityAnswer is what the fake host says for one provider.
type affinityAnswer struct {
	status    string
	authIndex string
	err       error
}

// withAffinityAnswers makes the host answer claude-sonnet-5-5 lookups for
// session "claude:s" per provider, with real statuses and errors.
func withAffinityAnswers(t *testing.T, answers map[string]affinityAnswer) {
	t.Helper()
	saved := affinityLookup
	affinityLookup = func(req pluginapi.HostAffinityLookupRequest) (pluginapi.HostAffinityLookupResponse, error) {
		a, ok := answers[req.Provider]
		if !ok || req.SessionID != "claude:s" || req.Model != "claude-sonnet-5-5" {
			return pluginapi.HostAffinityLookupResponse{Status: pluginapi.HostAffinityStatusUnbound}, nil
		}
		if a.err != nil {
			return pluginapi.HostAffinityLookupResponse{}, a.err
		}
		return pluginapi.HostAffinityLookupResponse{Status: a.status, AuthIndex: a.authIndex}, nil
	}
	t.Cleanup(func() { affinityLookup = saved })
}

// Review 2, finding 2: a bound answer from one provider never hides what the
// other candidates said. claude-sonnet-5-5 is registered on claude and
// antigravity, so both are asked.
func TestSessionBoundNeverOverridesTheOtherCandidates(t *testing.T) {
	bound := affinityAnswer{status: pluginapi.HostAffinityStatusBound, authIndex: "c-1"}
	cases := []struct {
		name  string
		other affinityAnswer
		want  string
	}{
		{"other ambiguous", affinityAnswer{status: pluginapi.HostAffinityStatusAmbiguous}, pluginapi.HostAffinityStatusAmbiguous},
		{"other failed", affinityAnswer{err: errTest}, pluginapi.HostAffinityStatusUnsupported},
		{"other unsupported", affinityAnswer{status: pluginapi.HostAffinityStatusUnsupported}, pluginapi.HostAffinityStatusUnsupported},
		{"other unknown status", affinityAnswer{status: "later"}, pluginapi.HostAffinityStatusUnsupported},
		{"other bound elsewhere", affinityAnswer{status: pluginapi.HostAffinityStatusBound, authIndex: "ag-1"}, pluginapi.HostAffinityStatusAmbiguous},
		{"other bound to the same", bound, pluginapi.HostAffinityStatusBound},
		{"other unbound", affinityAnswer{status: pluginapi.HostAffinityStatusUnbound}, pluginapi.HostAffinityStatusBound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetSessions(t)
			withHostModels(t, sampleModels)
			withAffinityAnswers(t, map[string]affinityAnswer{"claude": bound, "antigravity": tc.other})
			used("k", "claude:s", "claude", "claude-sonnet-5-5", "")

			got := lookupSession(defaultConfig(), testClient("k"), "s", "claude-sonnet-5-5", "")
			if got.Status != tc.want {
				t.Fatalf("session = %+v, want %s", got, tc.want)
			}
			if tc.want == pluginapi.HostAffinityStatusBound && got.AuthIndex != "c-1" {
				t.Fatalf("session = %+v, want bound to c-1", got)
			}
			if tc.want != pluginapi.HostAffinityStatusBound && got.AuthIndex != "" {
				t.Fatalf("session = %+v carries an account although not bound", got)
			}
		})
	}
}

// Without any bound answer, an explicit ambiguity wins over unbound, and
// unbound over a failed lookup.
func TestSessionUnboundOutcomes(t *testing.T) {
	cases := []struct {
		name          string
		claude, other affinityAnswer
		want          string
	}{
		{"ambiguous and unbound", affinityAnswer{status: pluginapi.HostAffinityStatusAmbiguous}, affinityAnswer{status: pluginapi.HostAffinityStatusUnbound}, pluginapi.HostAffinityStatusAmbiguous},
		{"unbound and failed", affinityAnswer{status: pluginapi.HostAffinityStatusUnbound}, affinityAnswer{err: errTest}, pluginapi.HostAffinityStatusUnbound},
		{"both failed", affinityAnswer{err: errTest}, affinityAnswer{err: errTest}, pluginapi.HostAffinityStatusUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetSessions(t)
			withHostModels(t, sampleModels)
			withAffinityAnswers(t, map[string]affinityAnswer{"claude": tc.claude, "antigravity": tc.other})
			used("k", "claude:s", "claude", "claude-sonnet-5-5", "")
			if got := lookupSession(defaultConfig(), testClient("k"), "s", "claude-sonnet-5-5", ""); got.Status != tc.want || got.AuthIndex != "" {
				t.Fatalf("session = %+v, want %s", got, tc.want)
			}
		})
	}
}
