package main

import (
	"fmt"
	"math"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// The native call boundary, kept free of cgo so every decision on it can be
// unit tested with synthetic lengths.

// maxEnvelopeBytes bounds every buffer crossing the boundary in either
// direction. The C ABI carries size_t lengths while cgo copies with a signed
// 32-bit int, so a length is checked before it is ever converted. 256 MiB is
// far above any legitimate management, usage or routing envelope; an
// inference request big enough to exceed it is declined by the router rather
// than copied.
const maxEnvelopeBytes = 256 << 20

// A limit at or above 2^31 would let a checked length still wrap in C.int.
const _ uint32 = math.MaxInt32 - maxEnvelopeBytes

// envelopeLimit is maxEnvelopeBytes; tests lower it to exercise the limit
// without allocating huge buffers.
var envelopeLimit uint64 = maxEnvelopeBytes

// methodHandler dispatches one plugin call; tests replace it to inject a
// panic.
var methodHandler = handleMethod

// pluginCall runs one host-to-plugin call behind the length checks and a
// last-resort panic boundary: a Go panic must answer with an error envelope,
// never unwind into the host process and kill it.
//
// view returns the length bytes of the request and is only called once the
// length is known to be within the limit. For model.route it may alias host
// memory that is valid only until the call returns, so nothing downstream may
// retain it.
func pluginCall(method string, length uint64, view func(n int) []byte) (raw []byte, failed bool) {
	defer func() {
		if r := recover(); r != nil {
			raw, failed = errorEnvelope("plugin_panic", fmt.Sprintf("%s: recovered from panic: %v", method, r)), true
		}
	}()
	if length > envelopeLimit {
		if method == pluginabi.MethodModelRoute {
			// Leave an oversized inference request to the host's normal
			// routing instead of failing it.
			return unhandledRoute, false
		}
		return errorEnvelope("request_too_large", fmt.Sprintf("%s: request of %d bytes exceeds the %d byte limit", method, length, envelopeLimit)), true
	}
	var request []byte
	if length > 0 && view != nil {
		request = view(int(length))
	}
	out, err := methodHandler(method, request)
	if err != nil {
		return errorEnvelope("plugin_error", err.Error()), true
	}
	if uint64(len(out)) > envelopeLimit {
		return errorEnvelope("response_too_large", fmt.Sprintf("%s: response of %d bytes exceeds the %d byte limit", method, len(out), envelopeLimit)), true
	}
	return out, false
}

// hostResponseLen validates the length of a buffer returned by a host
// callback before it is copied.
func hostResponseLen(length uint64) (int, error) {
	if length > envelopeLimit {
		return 0, fmt.Errorf("host response of %d bytes exceeds the %d byte limit", length, envelopeLimit)
	}
	return int(length), nil
}
