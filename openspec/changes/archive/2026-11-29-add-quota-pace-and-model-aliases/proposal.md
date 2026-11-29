## Why

The usage document reports how much of each quota window is left, but not how fast it
is being spent. With several people sharing one account, the owner cannot tell whether
the current pace will last until the window resets. Separately, clients hard-code model
versions (`claude-opus-5-5`, `gpt-6.2-sol`) that get retired; the owner wants to say
`opus` or `gpt-sol` and always get the newest model. Today that alias logic lives in the
`decision` plugin, which should only serve decision models.

## What Changes

- Keep a short in-memory history of every account's quota windows and publish, per window,
  a **pace multiplier**: actual burn rate divided by the rate that would exactly exhaust
  the remaining quota at reset (`1.0x` = lasts exactly, `2x` = runs out halfway), plus the
  burn per hour and the projected exhaustion time. Contract v2 only.
- Report which account a client session is bound to (`?session=<id>` on `usage`), using the
  host affinity lookup, so the client can show the quota it actually draws from.
- Publish **model family aliases** (`opus`, `sonnet`, `haiku`, `fable`, `gpt-astra`,
  `gpt-sol`, `gpt-terra`, `gpt-luna`, configurable) resolved to the newest registered model
  in the `well-known` contract v2.
- Route alias requests from any client to the resolved model (model router capability),
  moving this behaviour out of the `decision` plugin.
- Move to SDK v8.1.8 and the registration schema the model router needs; bump to 0.11.0.

## Capabilities

### New Capabilities
- `quota-pace`: burn-rate history, pace multiplier and exhaustion forecast per quota window, and the session-bound account.
- `model-aliases`: alias resolution to the newest registered model, published in the catalogue and applied to routing.

### Modified Capabilities
<!-- none: the repository has no main specs yet -->

## Impact

- Code: new `pace.go`, `aliases.go`; `quota.go` (sampling hook, v2 fields), `main.go`
  (registration, router method, `session` query), `discovery.go` (aliases in contract v2),
  `config.go` (`advanced.aliases`, `advanced.providerPreference`, pace tuning).
- Contract: v2 gains optional fields only; v1 unchanged byte for byte.
- Deployment: new versioned build and one CLIProxyAPI restart (10–15 s) on the production host.
- Follow-up in `abix5/cpa-decision`: drop its alias feature once this ships (separate release).
- Consumer: `pi-cliproxyapi` change `show-quota-pace-and-alias-models`.
