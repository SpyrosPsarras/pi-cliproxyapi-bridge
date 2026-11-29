## 1. Platform

- [x] 1.1 Bump the SDK to `CLIProxyAPI/v8 v8.1.8`, declare registration schema 6, version 0.11.0; verify with `go vet ./... && go test -count=1 ./...` and a successful `./build.sh`.

## 2. Quota pace

- [x] 2.1 Add `pace.go`: per `(authIndex, groupId)` sample history with lookback trimming and reset detection; unit tests for accumulation, trimming and both reset triggers.
- [x] 2.2 Compute `pace` (least-squares slope, multiplier, burnPerHour, exhaustAt, sampleMinutes) with the 15-minute / 3-sample minimum; tests for the 2.0x example, zero burn, exhausted window and too-short history.
- [x] 2.3 Record samples in `buildUsage` and attach `pace` to groups for contract v2 only; test that the v1 document is byte-identical with and without history.
- [x] 2.4 Add `advanced.paceLookbackMinutes` and `advanced.paceMinMinutes` with defaults 60 / 15; config test.

## 3. Session-bound account

- [x] 3.1 Add the `host.affinity.lookup` callback and attach `session: {status, authIndex}` at serve time when `session` and `model` query parameters are present; test that two sessions share one upstream fetch and differ only in `session`.

## 4. Model aliases

- [x] 4.1 Port alias resolution from `cpa-decision/aliases.go` with `advanced.aliases` and `advanced.providerPreference`; port its tests (newest base model, missing minor, tie-break, override, disable, invalid pattern rejected).
- [x] 4.2 Publish `aliases` in the `well-known` contract v2; test the v2 field and v1 byte-compatibility.
- [x] 4.3 Register the model router and route resolving aliases to the provider path; test that aliases are claimed and concrete ids are not.

## 5. Docs and rollout

- [x] 5.1 README: pace fields, `session` parameter, aliases and the new `advanced` keys; registry entry for v0.11.0.
- [ ] 5.2 Load test in a throwaway container on the production host next to anthropic-rewrite 0.4.0 and decision 0.1.0: plugins registered, usage v2 shows `pace` after 15 minutes, `haiku` chat request served by `claude-haiku-5-5`.
- [ ] 5.3 Deploy `pi-bridge-v0.11.0.so` with `store.version` and an auto-rollback restart; confirm health, all three plugins registered, Pi quota still shown.
- [ ] 5.4 In `abix5/cpa-decision`: remove the alias feature, release 0.2.0, deploy the same way; confirm `haiku` still resolves (now via pi-bridge).

## 6. Routing account (owner request, round 2)

- [ ] 6.1 Read `priority` and `weight` per auth file and `routing.strategy` from host config; publish `priority`, `weight`, `routing {active, share}` per account and `routing {strategy}` per document (v2 only); tests for the three scenarios and v1 byte-identity.
- [ ] 6.2 Track `lastServed` per (client key, session) from usage records with the 4096 / 24 h bounds; publish in `session.lastServed`; tests for fallback account, other-key isolation and eviction.
- [x] 6.3 Publish `pattern` on every alias entry; test.
