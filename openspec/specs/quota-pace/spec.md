# quota-pace Specification

## Purpose
Publish, per account quota window, how fast it is being spent (pace multiplier, burn per hour, exhaustion forecast), which account a client session is bound to, and the routing priority, weight and active tier, so clients can tell whether quota will last until reset.

## Requirements

### Requirement: Quota history is sampled per account window
The bridge SHALL record a `(time, remainingFraction, resetTime)` sample for every quota group of every supported account each time it fetches quota from upstream, keyed by `(authIndex, group id)`, and SHALL keep samples no older than the configured lookback (default 60 minutes) in memory.

#### Scenario: Samples accumulate across refreshes
- **WHEN** the bridge refreshes quota three times, 2 minutes apart, for an account with a `five-hour` group
- **THEN** that group has three samples in its history

#### Scenario: Concurrent polls sample once
- **WHEN** two clients miss the usage cache at the same moment
- **THEN** upstream quota is fetched once and each group gains one sample

#### Scenario: Window reset clears history
- **WHEN** a new sample's `resetTime` differs from the previous sample's by more than 60 seconds, or its remaining fraction is higher than the previous sample's by more than 0.02
- **THEN** the history for that group is cleared and starts from the new sample

### Requirement: Pace is published for windows with enough history
For contract v2 the bridge SHALL add a `pace` object to every quota group whose history spans at least 15 minutes, holds at least 3 samples, and has a known reset time. The object SHALL contain `multiplier` (burn rate divided by `remaining / timeToReset`), `burnPerHour` (fraction of the window spent per hour), `exhaustAt` (RFC 3339 projection, omitted when the burn rate is not positive) and `sampleMinutes`. Burn rate SHALL be the least-squares slope of remaining fraction over time.

#### Scenario: Burning twice the sustainable rate
- **WHEN** a group has 0.40 remaining, resets in 4 hours, and its history shows 0.20 spent per hour
- **THEN** `pace.multiplier` is 2.0, `pace.burnPerHour` is 0.20 and `pace.exhaustAt` is 2 hours from now

#### Scenario: No consumption
- **WHEN** the remaining fraction did not change over the history
- **THEN** `pace.multiplier` is 0 and `pace.exhaustAt` is absent

#### Scenario: Too little history
- **WHEN** a group has samples spanning only 10 minutes
- **THEN** the group carries no `pace` field

#### Scenario: Contract v1 is unchanged
- **WHEN** a client requests the usage document with contract v1
- **THEN** the response contains no `pace` fields and is byte-identical to the response without this feature

### Requirement: Usage reports the session-bound account
When the `usage` request carries `session=<id>` and `model=<model>` query parameters, the bridge SHALL ask the host affinity lookup for that session and SHALL add `session: {status, authIndex}` to the contract v2 document, where `status` is the host's outcome (`bound`, `unbound`, `ambiguous`, `unsupported`). The binding SHALL only be reported to a client key that the host's usage records show was successfully served under that exact session identity within the last 24 hours, counted from that key's own latest request; another key's traffic SHALL NOT extend it. A session id carrying a host identity prefix (for example `codex:`) SHALL match only that identity; a bare id SHALL select the caller's one unexpired identity that reduces to it, and none when there are several. The host SHALL be asked about the selected exact identity. A selected identity without a known host prefix SHALL read as `unbound` without a host lookup, because the host expands a bare id across every prefix. For any other caller the status SHALL be `unbound` without a host lookup. An alias SHALL be resolved to its routed model whether or not `provider` is given, and every candidate provider SHALL be asked. Any explicit `ambiguous` answer, or bound answers naming different accounts, SHALL make the status `ambiguous`; the status SHALL be `bound` only when at least one candidate names an account and every other candidate is unbound or names the same account; a bound answer alongside a failed, unsupported or unrecognised answer SHALL be `unsupported` without an `authIndex`; with no bound answer `ambiguous` SHALL take precedence over `unbound`, and `unbound` over `unsupported`.

#### Scenario: Session bound to an account
- **WHEN** a client requests usage with a session id that the host has bound to auth index `abc`
- **THEN** the document contains `session.status = "bound"` and `session.authIndex = "abc"`

#### Scenario: Another key knows the session id
- **WHEN** a client key that never sent a request in a session asks for that session's binding
- **THEN** the document contains `session.status = "unbound"` and no `authIndex`

#### Scenario: Same suffix in another namespace
- **WHEN** key A was served under `codex:X`, key B under `claude:X`, and key B asks for `codex:X`
- **THEN** key B's document contains `session.status = "unbound"` and the host is not asked

#### Scenario: Observed identity without a prefix
- **WHEN** the key was served under a session id that carries no host identity prefix and asks for that session
- **THEN** the document contains `session.status = "unbound"` and the host is not asked

#### Scenario: Ownership expires per key
- **WHEN** key A's last request in a session is older than 24 hours while key B still uses the session
- **THEN** key A's document contains `session.status = "unbound"`

#### Scenario: Different accounts on two providers
- **WHEN** a concrete model is served by two providers and the session is bound to a different account on each
- **THEN** the document contains `session.status = "ambiguous"`

#### Scenario: One provider bound, another ambiguous
- **WHEN** the host answers `bound` to account `c-1` for one candidate provider and `ambiguous` for another
- **THEN** the document contains `session.status = "ambiguous"` and no `authIndex`

#### Scenario: One provider bound, another lookup failed
- **WHEN** the host answers `bound` for one candidate provider and the lookup for another fails
- **THEN** the document contains `session.status = "unsupported"` and no `authIndex`

#### Scenario: Shared cache stays shared
- **WHEN** two clients with different session ids request usage within the cache TTL
- **THEN** upstream quota is fetched once and only the `session` field differs between the two responses

### Requirement: Usage reports routing priority, weight and the active routing tier
For contract v2 every account SHALL carry `priority` (integer, 0 when unset), `weight` (integer, 1 when unset) and `routing: {active, share}`. Per provider, the active tier SHALL be the available accounts with the highest priority. An account SHALL be unavailable when disabled, or when the host reports it unavailable without a cooldown deadline; an account the host reports unavailable with a deadline SHALL be unavailable only until that deadline, compared with the time the document is served. When the request names a `model`, alias resolved and thinking suffix ignored, a provider with at least one credential registering that model SHALL consider only the credentials registering it, from the host's registrations read with the same refresh, a credential registering that model only when one of its registered ids equals the routed model case-insensitively (a `<provider>/` prefixed id is a different model); otherwise the tier SHALL be a provider-level estimate. Reading the registrations SHALL NOT delay or fail a v1 or v2 quota refresh beyond a short bound: when the host does not answer in time the document SHALL be built and cached without them, a late answer SHALL NOT change it, and at most one registration read SHALL be outstanding at a time. `active` SHALL be true exactly for the accounts of the active tier, and `share` SHALL be each active account's expected fraction of new requests: `weight / sum(weights)` under `weighted-round-robin`, `1/n` under `round-robin`, and 1 for the first account under `fill-first`. The document SHALL carry `routing: {strategy}` read from the host configuration (default `round-robin`). Priorities, weights, cooldowns and the strategy SHALL come from the same refresh as the cached quota document they are attached to; a refresh under an older configuration SHALL NOT change what a newer configuration serves.

#### Scenario: Higher priority wins
- **WHEN** codex accounts A (priority 100) and B (priority 50) are both available
- **THEN** A has `routing.active = true, share = 1` and B has `routing.active = false, share = 0`

#### Scenario: Top account unavailable
- **WHEN** account A (priority 100) is in cooldown and B (priority 50) is available
- **THEN** B is the active tier with `share = 1`

#### Scenario: Old configuration finishes last
- **WHEN** a refresh started under the previous configuration completes after the current configuration's refresh with different priorities
- **THEN** documents served under the current configuration keep the current refresh's priorities and active tier

#### Scenario: Cooldown deadline passes
- **WHEN** account A (priority 100) was reported unavailable with a cooldown deadline and the cached document is served after that deadline
- **THEN** A is the active tier again

#### Scenario: Registrations stall
- **WHEN** the host's registration read does not return while v1 and v2 quota are requested from cold caches
- **THEN** both are served within the bound, v2 with the provider-level estimate, and no further registration read is started until the stalled one returns

#### Scenario: Prefixed-only registration is a different model
- **WHEN** codex account A (priority 100) registers only `codex/gpt-6.2-terra`, account B (priority 10) registers `gpt-6.2-terra`, and the request names `model=gpt-6.2-terra`
- **THEN** B is the only active codex account, and for `model=codex/gpt-6.2-terra` A is

#### Scenario: Top account does not register the model
- **WHEN** codex account A (priority 100) does not register `gpt-6.2-terra`, account B (priority 50) does, and the request names `model=gpt-6.2-terra`
- **THEN** B has `routing.active = true, share = 1` and A has `routing.active = false`

#### Scenario: Weighted tie
- **WHEN** strategy is `weighted-round-robin` and two priority-100 accounts have weights 3 and 1
- **THEN** their shares are 0.75 and 0.25
