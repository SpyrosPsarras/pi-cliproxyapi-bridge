# model-aliases Specification

## Purpose
Resolve model family aliases (opus, sonnet, gpt-sol, …) to the newest model registered in CLIProxyAPI, publish the resolution in the well-known catalogue and route alias requests to it without ever shadowing a concrete model or blocking routing.

## Requirements

### Requirement: Aliases resolve to the newest registered model
The bridge SHALL resolve each alias by matching its anchored pattern against the model ids registered for all credentials (`host.auth.models`), treating every capture group as a numeric version component, and SHALL pick the highest version. Patterns SHALL be matched against the id without a `<provider>/` prefix, but the resolved target SHALL be the id exactly as registered, the unprefixed one when both are registered. On equal versions the provider earlier in `providerPreference` (default `claude`, `codex`) SHALL win. Built-in aliases are `opus`, `sonnet`, `haiku`, `fable` (`^claude-<family>-(\d+)(?:-(\d+))?$`) and `gpt-astra`, `gpt-sol`, `gpt-terra`, `gpt-luna` (`^gpt-(\d+)(?:\.(\d+))?-<family>$`). `advanced.aliases` SHALL add or override aliases; an empty pattern SHALL disable one.

#### Scenario: Newest base model wins
- **WHEN** `claude-opus-4-8`, `claude-opus-5-5` and `claude-opus-5-5-thinking` are registered
- **THEN** `opus` resolves to `claude-opus-5-5`

#### Scenario: Missing minor version counts as zero
- **WHEN** `gpt-6-luna` is the only luna model registered
- **THEN** `gpt-luna` resolves to `gpt-6-luna`

#### Scenario: Alias with no match
- **WHEN** no registered model matches `fable`
- **THEN** `fable` is not published and requests for it are not claimed

#### Scenario: Prefixed-only registration
- **WHEN** `claude/claude-opus-5-5` is the only opus model registered for provider `claude`
- **THEN** `opus` resolves to `claude/claude-opus-5-5`, never to an unregistered `claude-opus-5-5`

### Requirement: Alias names never shadow other models
A name the host registers as a model id SHALL never be treated as an alias, in routing or publication, even when it is configured as one. An alias named after a protected model (the decision plugin's models and `advanced.protected_models`) SHALL make the configuration invalid.

#### Scenario: Registered name wins
- **WHEN** the host registers a model with the id `opus`
- **THEN** a request for `opus` is not claimed by the bridge and `opus` is not published as an alias

#### Scenario: Decision model configured as an alias
- **WHEN** `advanced.aliases` defines `pplx-decider`
- **THEN** the configuration is rejected as invalid

### Requirement: Model list freshness is bounded and never blocks routing
The bridge SHALL use a model list snapshot for 60 seconds, then serve it while a single background refresh replaces it, SHALL wait 10 seconds after a failed refresh before the next, and SHALL never use a snapshot older than 5 minutes. With no usable snapshot an alias request SHALL wait at most 1 second and otherwise SHALL be left to the host's normal routing. A requested name that is not an alias SHALL be decided without a lock, a host call or decoding the request body.

#### Scenario: Slow refresh
- **WHEN** a refresh of an expired snapshot is slow
- **THEN** alias requests keep being routed from the last snapshot and only one refresh runs

#### Scenario: Retired model
- **WHEN** the host stops registering an alias's target and refreshes keep failing
- **THEN** the alias is no longer routed once the snapshot is 5 minutes old

### Requirement: Aliases are published in the catalogue
The `well-known` contract v2 SHALL contain `aliases: [{alias, model, provider}]` for every alias that currently resolves, taken per request from the same model list snapshot as routing rather than from the cached catalogue. Contract v1 SHALL be unchanged.

#### Scenario: Catalogue lists the resolution
- **WHEN** a client fetches `well-known` with contract v2 while `opus` resolves to `claude-opus-5-5` on provider `claude`
- **THEN** the document contains `{"alias":"opus","model":"claude-opus-5-5","provider":"claude"}`

### Requirement: Alias requests are routed to the resolved model
The bridge SHALL register a model router that, for a requested model equal (case-insensitively) to a resolving alias, routes the request to the resolved provider and model through the normal provider path. A concrete model id SHALL never be treated as an alias.

#### Scenario: Chat request with an alias
- **WHEN** a client sends a chat request with `model: "haiku"` while `haiku` resolves to `claude-haiku-5-5`
- **THEN** the request is served by `claude-haiku-5-5` through the `claude` provider with the usual priorities and session affinity

#### Scenario: Concrete id passes through
- **WHEN** a client sends `model: "claude-opus-5-5"`
- **THEN** the router does not handle the request

### Requirement: Published aliases carry their pattern
Each entry in the `well-known` v2 `aliases` list SHALL include `pattern`, the anchored regular expression used for resolution, so clients can tell which concrete models belong to the alias family.

#### Scenario: Pattern published
- **WHEN** `opus` resolves with its built-in pattern
- **THEN** its entry contains `"pattern": "^claude-opus-(\\d+)(?:-(\\d+))?$"`
