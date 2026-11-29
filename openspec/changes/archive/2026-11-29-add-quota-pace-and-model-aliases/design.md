## Context

pi-bridge 0.10.0 (after the merged community PRs) builds the usage document on demand:
`handleUsage` serves a cached document per client key and refreshes it from upstream at most
once per `usageTTLSeconds` (default 120 s). Pi polls every 15 s, so in practice every live
account is refreshed every two minutes while anyone is using Pi. Quota groups carry
`remainingFraction` and `resetTime` only. The plugin registers `management_api` and
`usage_plugin` with registration schema 1 on SDK v8.0.63; the host runs v8.1.8.

Family aliases were prototyped in `abix5/cpa-decision` (`aliases.go`): anchored regexps,
capture groups as version components, `host.auth.models` cached for a minute, provider
preference on ties, routed via `ModelRouteTargetProvider`. That code is proven in
production and moves here mostly as is.

## Goals / Non-Goals

**Goals:**
- A pace multiplier per window that answers "will it last until reset at this rate?".
- The account a given Pi session actually draws from.
- One source of truth for aliases: catalogue for Pi, routing for every other client.

**Non-Goals:**
- Persisting history across host restarts (a fresh 15 minutes of history is acceptable).
- Per-user or per-key attribution of consumption: quota is per account, shared by everyone.
- Any automatic model selection or routing by task: that lives in Pi.

## Decisions

- **Sample on upstream refresh, not on a ticker.** Every refresh already touches every
  account; adding a background poller would raise upstream load and needs a lifecycle the
  plugin does not have. If nobody polls, nobody needs the pace.
- **Least-squares slope over the lookback window** (default 60 min, min 15 min / 3 samples)
  instead of first-to-last difference: quota providers round to whole percents, so two-point
  differences jitter between 0 and several x.
- **Multiplier = burn / (remaining / timeToReset).** `< 1` means the quota lasts; the client
  hides it then. A window with 0 remaining reports multiplier 0 and no `exhaustAt`.
- **Reset detection** by `resetTime` moving more than 60 s or remaining rising more than
  0.02 (provider rounding never raises the value that much within a window).
- **Session lookup is per request, outside the shared cache.** `host.affinity.lookup` is a
  cheap in-process call; the shared document is decoded once per cached body and the
  `session` field is attached at serve time, as `client` already is.
- **Aliases move here**, decision keeps only System One. Router registration needs a newer
  registration schema; bump the SDK to v8.1.8 and declare schema 6, matching the other two
  production plugins. Verify the plugin still loads next to anthropic-rewrite and decision.
- **Alias config** lives in `advanced` JSON (`aliases`, `providerPreference`) like the rest
  of the tunables, not as new top-level panel fields.

## Risks / Trade-offs

- [Schema bump changes how the host talks to the plugin] → load test in a throwaway
  container on the production host with all three plugins before rollout; keep 0.9.1 as the
  rollback build.
- [Two routers claim the same alias during migration] → ship bridge first with aliases, then
  release decision without them; until then both resolve identically, so the outcome is the
  same whichever claims first.
- [Pace is noisy right after a reset] → the 15-minute minimum hides it; the client also hides
  multipliers below 1.0.
- [Memory] → at most accounts × groups × 30 samples (60 min / 2 min); negligible.

## Review Fixes

An independent review blocked the first implementation; the fixes keep the contract shapes and
settle these points:

- **Router cost and safety.** `model.route` sees every inference request. It reads only
  `RequestedModel` from a zero-copy view of the host buffer, decides non-alias names with one
  atomic load and a map lookup, and declines envelopes over 256 MiB. Every buffer length is
  checked before a `size_t` → `C.int` conversion, and a Go panic answers with an error envelope.
- **Model list freshness.** Fresh for 60 s, then served while one background refresh runs; 10 s
  back-off after a failure; never used past 5 minutes; a cold alias request waits at most 1 s and
  otherwise passes through. `well-known` v2 attaches aliases per request from the same snapshot.
- **Eligibility.** A registered model id is never an alias; decision model names and
  `protected_models` cannot be configured as aliases. Targets are exact registered ids.
- **Session visibility.** The host lookup is not caller-scoped, so the plugin records from
  `usage.handle` which client key used which session and answers only that key. A binding is
  `bound` only when all candidate providers name one account.
- **Config keys.** The camelCase spellings in this change are accepted next to snake_case.

## Migration Plan

1. Release 0.11.0, build `pi-bridge-v0.11.0.so`, test in a throwaway container.
2. Put the file next to 0.9.1, set `store.version: 0.11.0`, restart with auto-rollback.
3. Release `cpa-decision` without aliases and deploy it the same way.
Rollback: `store.version: 0.9.1` and restart.

## Open Questions

- None blocking. Lookback and minimum history are tunable in `advanced` if 60/15 min feel wrong.
