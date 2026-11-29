package main

import (
	"bytes"
	"encoding/json"
	"math"
	"runtime"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// routeEnvelope encodes a model.route request the way the host does, with a
// request body of bodySize bytes.
func routeEnvelope(t *testing.T, requested string, bodySize int) []byte {
	t.Helper()
	body := bytes.Repeat([]byte("x"), bodySize)
	raw, err := json.Marshal(rpcModelRouteRequest{
		ModelRouteRequest: pluginapi.ModelRouteRequest{
			SourceFormat:   "openai",
			RequestedModel: requested,
			Body:           body,
			Metadata:       map[string]any{"k": "v"},
		},
		HostCallbackID: "cb",
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func decodeRoute(t *testing.T, raw []byte) pluginapi.ModelRouteResponse {
	t.Helper()
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("envelope: %v %s", err, raw)
	}
	var resp pluginapi.ModelRouteResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

// A request for a concrete model must not pay for decoding the inference
// body: the router reads the requested model name and nothing else.
func TestRouteDoesNotDecodeTheBodyOfAPassThroughRequest(t *testing.T) {
	withHostModels(t, sampleModels)
	raw := routeEnvelope(t, "claude-opus-5-5", 8<<20)

	const runs = 5
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for i := 0; i < runs; i++ {
		out, err := handleMethod(pluginabi.MethodModelRoute, raw)
		if err != nil {
			t.Fatal(err)
		}
		if decodeRoute(t, out).Handled {
			t.Fatal("concrete model was claimed")
		}
	}
	runtime.ReadMemStats(&after)
	perCall := (after.TotalAlloc - before.TotalAlloc) / runs
	if perCall > 64<<10 {
		t.Fatalf("pass-through route allocated %d bytes per call for an 8 MiB body, want < 64 KiB", perCall)
	}
}

// An alias is still routed when the request carries a large body.
func TestRouteClaimsAliasWithLargeBody(t *testing.T) {
	withHostModels(t, sampleModels)
	out, err := handleMethod(pluginabi.MethodModelRoute, routeEnvelope(t, "opus", 1<<20))
	if err != nil {
		t.Fatal(err)
	}
	if resp := decodeRoute(t, out); !resp.Handled || resp.TargetModel != "claude-opus-5-5" {
		t.Fatalf("route = %+v", resp)
	}
}

// The requested model is found whatever the key order.
func TestRouteRequestedModelInAnyKeyOrder(t *testing.T) {
	raw := []byte(`{"Body":"eHh4","Plugin":{"Name":"p","ConfigFields":[{"Name":"a"}]},"requestedmodel":"Opus","Stream":true}`)
	if got, ok := routeRequestedModel(raw); !ok || got != "Opus" {
		t.Fatalf("requested model = %q ok=%v", got, ok)
	}
	for _, bad := range []string{``, `[]`, `{"RequestedModel":1}`, `{"Body":"x"}`, `{"RequestedModel":`} {
		if got, ok := routeRequestedModel([]byte(bad)); ok {
			t.Fatalf("%q decoded as %q", bad, got)
		}
	}
}

func withEnvelopeLimit(t *testing.T, limit uint64) {
	t.Helper()
	saved := envelopeLimit
	envelopeLimit = limit
	t.Cleanup(func() { envelopeLimit = saved })
}

func envelopeErrorCode(t *testing.T, raw []byte) string {
	t.Helper()
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("envelope: %v %s", err, raw)
	}
	if env.OK || env.Error == nil {
		t.Fatalf("want an error envelope, got %s", raw)
	}
	return env.Error.Code
}

func mustNotRead(t *testing.T) func(int) []byte {
	return func(n int) []byte {
		t.Fatalf("request of %d bytes was read despite exceeding the limit", n)
		return nil
	}
}

// Lengths that do not fit the copy routine's signed int are refused before
// any conversion; a route is declined, anything else is an error.
func TestOversizedRequestsAreRefusedBeforeCopy(t *testing.T) {
	for _, length := range []uint64{maxEnvelopeBytes + 1, 1 << 31, 1 << 32, math.MaxUint64} {
		raw, failed := pluginCall(pluginabi.MethodModelRoute, length, mustNotRead(t))
		if failed || decodeRoute(t, raw).Handled {
			t.Fatalf("route of %d bytes: failed=%v %s, want a quiet pass-through", length, failed, raw)
		}
		raw, failed = pluginCall(pluginabi.MethodManagementHandle, length, mustNotRead(t))
		if !failed || envelopeErrorCode(t, raw) != "request_too_large" {
			t.Fatalf("management request of %d bytes: failed=%v %s", length, failed, raw)
		}
	}
	if raw, failed := pluginCall(pluginabi.MethodUsageHandle, maxEnvelopeBytes, func(n int) []byte { return nil }); failed {
		t.Fatalf("a request at the limit must be accepted: %s", raw)
	}
}

func TestOversizedResponseIsAnError(t *testing.T) {
	withEnvelopeLimit(t, 16)
	saved := methodHandler
	methodHandler = func(string, []byte) ([]byte, error) { return bytes.Repeat([]byte("x"), 17), nil }
	t.Cleanup(func() { methodHandler = saved })
	raw, failed := pluginCall("any", 0, nil)
	if !failed || envelopeErrorCode(t, raw) != "response_too_large" {
		t.Fatalf("failed=%v %s", failed, raw)
	}
}

// A panic in a handler answers with an error envelope instead of unwinding
// into the host.
func TestHandlerPanicBecomesErrorEnvelope(t *testing.T) {
	saved := methodHandler
	methodHandler = func(string, []byte) ([]byte, error) {
		var m map[string]int
		m["boom"]++ // nil map write
		return nil, nil
	}
	t.Cleanup(func() { methodHandler = saved })
	raw, failed := pluginCall(pluginabi.MethodModelRoute, 2, func(int) []byte { return []byte("{}") })
	if !failed || envelopeErrorCode(t, raw) != "plugin_panic" {
		t.Fatalf("failed=%v %s", failed, raw)
	}
}

func TestHostResponseLengthIsChecked(t *testing.T) {
	for _, length := range []uint64{maxEnvelopeBytes + 1, 1 << 31, math.MaxUint64} {
		if _, err := hostResponseLen(length); err == nil {
			t.Fatalf("host response of %d bytes accepted", length)
		}
	}
	if n, err := hostResponseLen(4096); err != nil || n != 4096 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}
