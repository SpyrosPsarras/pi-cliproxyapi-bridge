## ADDED Requirements

### Requirement: Aliases resolve to the newest registered model
The bridge SHALL resolve each alias by matching its anchored pattern against the model ids registered for all credentials (`host.auth.models`, cached for at most 60 seconds), treating every capture group as a numeric version component, and SHALL pick the highest version. On equal versions the provider earlier in `providerPreference` (default `claude`, `codex`) SHALL win. Built-in aliases are `opus`, `sonnet`, `haiku`, `fable` (`^claude-<family>-(\d+)(?:-(\d+))?$`) and `gpt-astra`, `gpt-sol`, `gpt-terra`, `gpt-luna` (`^gpt-(\d+)(?:\.(\d+))?-<family>$`). `advanced.aliases` SHALL add or override aliases; an empty pattern SHALL disable one.

#### Scenario: Newest base model wins
- **WHEN** `claude-opus-4-8`, `claude-opus-5-5` and `claude-opus-5-5-thinking` are registered
- **THEN** `opus` resolves to `claude-opus-5-5`

#### Scenario: Missing minor version counts as zero
- **WHEN** `gpt-6-luna` is the only luna model registered
- **THEN** `gpt-luna` resolves to `gpt-6-luna`

#### Scenario: Alias with no match
- **WHEN** no registered model matches `fable`
- **THEN** `fable` is not published and requests for it are not claimed

### Requirement: Aliases are published in the catalogue
The `well-known` contract v2 SHALL contain `aliases: [{alias, model, provider}]` for every alias that currently resolves. Contract v1 SHALL be unchanged.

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
