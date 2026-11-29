package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Family aliases let a client ask for "opus" or "gpt-sol" and always get the
// newest registered model of that family. The catalogue publishes the
// resolution for Pi; the model router applies it for every other client.

// defaultFamilyAliases maps a family alias to a pattern over registered model
// ids. Every capture group is a version component; the highest version wins.
// Patterns are anchored so dated or suffixed variants never shadow the base id.
var defaultFamilyAliases = map[string]string{
	"opus":      `^claude-opus-(\d+)(?:-(\d+))?$`,
	"sonnet":    `^claude-sonnet-(\d+)(?:-(\d+))?$`,
	"haiku":     `^claude-haiku-(\d+)(?:-(\d+))?$`,
	"fable":     `^claude-fable-(\d+)(?:-(\d+))?$`,
	"gpt-astra": `^gpt-(\d+)(?:\.(\d+))?-astra$`,
	"gpt-sol":   `^gpt-(\d+)(?:\.(\d+))?-sol$`,
	"gpt-terra": `^gpt-(\d+)(?:\.(\d+))?-terra$`,
	"gpt-luna":  `^gpt-(\d+)(?:\.(\d+))?-luna$`,
}

// defaultProtectedModels are model names owned by the decision plugin. They
// can never be configured as aliases: the host takes the first router that
// claims a request, so a matching alias would steal decision traffic.
var defaultProtectedModels = []string{"pplx-decider", "pplx-decider-flash", "lingdt-decision-fast"}

type compiledAlias struct {
	name    string
	pattern *regexp.Regexp
}

// compileAliases merges the configured aliases over the built-in ones. An
// empty pattern switches an alias off; an invalid pattern, or an alias named
// after a protected model, is an error. Patterns are compiled here, once per
// configuration load.
func compileAliases(configured map[string]string, protected []string) (map[string]compiledAlias, error) {
	merged := map[string]string{}
	for k, v := range defaultFamilyAliases {
		merged[k] = v
	}
	for k, v := range configured {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" {
			continue
		}
		if strings.TrimSpace(v) == "" {
			delete(merged, k)
			continue
		}
		merged[k] = v
	}
	reserved := map[string]bool{}
	for _, name := range append(append([]string(nil), defaultProtectedModels...), protected...) {
		reserved[strings.ToLower(strings.TrimSpace(name))] = true
	}
	out := make(map[string]compiledAlias, len(merged))
	for name, expr := range merged {
		if reserved[name] {
			return nil, fmt.Errorf("alias %q is a protected model name", name)
		}
		re, err := regexp.Compile(expr)
		if err != nil {
			return nil, fmt.Errorf("alias %q: %w", name, err)
		}
		out[name] = compiledAlias{name: name, pattern: re}
	}
	return out, nil
}

// registeredModel is one model id offered by one credential provider. id is
// exactly as registered: it is what a route targets and what is published.
type registeredModel struct {
	provider string
	id       string
}

// matchKey is the name alias patterns are matched against: the registered id
// without a "<provider>/" prefix. The host can register only the prefixed
// form, so the key is never used as a target.
func (m registeredModel) matchKey() string {
	if p, rest, ok := strings.Cut(m.id, "/"); ok && strings.EqualFold(p, m.provider) {
		return rest
	}
	return m.id
}

func (m registeredModel) prefixed() bool { return m.matchKey() != m.id }

// resolveAlias picks the highest-version model matching the alias. On equal
// versions the provider earlier in preference wins, then an unprefixed id.
func resolveAlias(alias compiledAlias, models []registeredModel, preference []string) (registeredModel, bool) {
	var best registeredModel
	var bestVersion []int
	found := false
	for _, m := range models {
		groups := alias.pattern.FindStringSubmatch(m.matchKey())
		if groups == nil {
			continue
		}
		version := make([]int, 0, len(groups)-1)
		for _, g := range groups[1:] {
			n, _ := strconv.Atoi(g) // a missing optional component counts as 0
			version = append(version, n)
		}
		cmp := compareVersions(version, bestVersion)
		if cmp == 0 && found {
			if r, br := providerRank(m.provider, preference), providerRank(best.provider, preference); r != br {
				cmp = br - r
			} else if best.prefixed() && !m.prefixed() {
				cmp = 1
			}
		}
		if !found || cmp > 0 {
			best, bestVersion, found = m, version, true
		}
	}
	return best, found
}

func providerRank(provider string, preference []string) int {
	for i, p := range preference {
		if strings.EqualFold(p, provider) {
			return i
		}
	}
	return len(preference)
}

func compareVersions(a, b []int) int {
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	return 0
}

// Catalog freshness. Routing must never queue behind the host: in v8.1.8
// host.auth.models enumerates credentials synchronously and cannot be
// cancelled once called.
const (
	// catalogFreshFor is how long a snapshot is used without refreshing.
	catalogFreshFor = time.Minute
	// catalogMaxAge bounds staleness: past it a snapshot is never used, so
	// a retired model stops being routed or published at most this long
	// after the host stops listing it, even while refreshes keep failing.
	catalogMaxAge = 5 * time.Minute
	// catalogRetryAfter is the pause after a failed refresh before another
	// is attempted.
	catalogRetryAfter = 10 * time.Second
	// catalogColdWait is how long a caller with no usable snapshot waits for
	// the refresh it triggered before passing the request through.
	catalogColdWait = time.Second
)

type catalogSnapshot struct {
	models []registeredModel
	// fetched is when the fetch that produced the snapshot started.
	fetched time.Time
}

// hostModelCatalog caches host.auth.models. Readers load the snapshot
// atomically and never wait on a refresh while a usable one exists: a
// snapshot past catalogFreshFor is still served while one background
// refresh replaces it. With no snapshot younger than catalogMaxAge a caller
// waits at most coldWait for that refresh and otherwise gets nothing, which
// leaves an alias request to the next router instead of a guessed target.
// At most one refresh runs at a time, and a failure is not retried before
// retryAfter.
type hostModelCatalog struct {
	fetch func() ([]registeredModel, error)
	// now is the clock; nil means time.Now.
	now func() time.Time

	freshFor, maxAge, retryAfter, coldWait time.Duration

	snap atomic.Pointer[catalogSnapshot]

	mu       sync.Mutex
	inflight chan struct{} // closed when the running refresh ends; nil when none runs
	retryAt  time.Time
}

func newHostModelCatalog(fetch func() ([]registeredModel, error)) *hostModelCatalog {
	return &hostModelCatalog{
		fetch:      fetch,
		freshFor:   catalogFreshFor,
		maxAge:     catalogMaxAge,
		retryAfter: catalogRetryAfter,
		coldWait:   catalogColdWait,
	}
}

func (c *hostModelCatalog) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// get returns the current model list, or false when no snapshot is usable.
func (c *hostModelCatalog) get() ([]registeredModel, bool) {
	now := c.clock()
	if s := c.snap.Load(); s != nil {
		age := now.Sub(s.fetched)
		if age < c.freshFor {
			return s.models, true
		}
		if age < c.maxAge {
			c.startRefresh(now)
			return s.models, true
		}
	}
	done := c.startRefresh(now)
	if done == nil {
		return nil, false // a recent failure is backing off
	}
	timer := time.NewTimer(c.coldWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		return nil, false
	}
	if s := c.snap.Load(); s != nil && c.clock().Sub(s.fetched) < c.maxAge {
		return s.models, true
	}
	return nil, false
}

// startRefresh starts a background refresh unless one is running or a
// failure is backing off, and returns the channel of the running refresh.
func (c *hostModelCatalog) startRefresh(now time.Time) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inflight != nil {
		return c.inflight
	}
	if now.Before(c.retryAt) {
		return nil
	}
	done := make(chan struct{})
	c.inflight = done
	go c.refresh(done)
	return done
}

func (c *hostModelCatalog) refresh(done chan struct{}) {
	started := c.clock()
	var models []registeredModel
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("host.auth.models: recovered from panic: %v", r)
			}
		}()
		models, err = c.fetch()
	}()

	c.mu.Lock()
	if err == nil {
		c.snap.Store(&catalogSnapshot{models: models, fetched: started})
		c.retryAt = time.Time{}
	} else {
		c.retryAt = c.clock().Add(c.retryAfter)
	}
	c.inflight = nil
	c.mu.Unlock()
	close(done)
}

var hostModels = newHostModelCatalog(fetchHostModels)

func fetchHostModels() ([]registeredModel, error) {
	raw, err := callHost(pluginabi.MethodHostAuthModels, pluginapi.HostAuthModelsRequest{})
	if err != nil {
		return nil, err
	}
	var resp pluginapi.HostAuthModelsResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decode host.auth.models: %w", err)
	}
	return registeredModelsFrom(resp), nil
}

func registeredModelsFrom(resp pluginapi.HostAuthModelsResponse) []registeredModel {
	seen := map[registeredModel]bool{}
	out := []registeredModel{}
	for _, cred := range resp.Credentials {
		provider := strings.ToLower(strings.TrimSpace(cred.Provider))
		for _, id := range cred.Models {
			// Kept exactly as registered, prefix included: see matchKey.
			id = strings.TrimSpace(id)
			m := registeredModel{provider: provider, id: id}
			if id != "" && provider != "" && !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].id != out[j].id {
			return out[i].id < out[j].id
		}
		return out[i].provider < out[j].provider
	})
	return out
}

// resolveFamilyAlias resolves a requested model name if it is an alias that
// currently matches a registered model. A name that is not an alias costs a
// map lookup only.
func resolveFamilyAlias(cfg pluginConfig, requested string) (registeredModel, bool) {
	name := strings.ToLower(strings.TrimSpace(requested))
	alias, ok := cfg.familyAliases[name]
	if !ok {
		return registeredModel{}, false
	}
	models, ok := hostModels.get()
	if !ok {
		return registeredModel{}, false
	}
	return eligibleAlias(cfg, name, alias, models)
}

// eligibleAlias is the one resolution routing and publication share. A name
// the host registers as a model id is that model, never an alias: the host
// accepts the first router that claims a request, so claiming it would
// rewrite traffic meant for the concrete model.
func eligibleAlias(cfg pluginConfig, name string, alias compiledAlias, models []registeredModel) (registeredModel, bool) {
	for _, m := range models {
		if strings.EqualFold(m.id, name) {
			return registeredModel{}, false
		}
	}
	return resolveAlias(alias, models, cfg.advanced.ProviderPreference)
}

// publishedAlias is one resolved alias in the well-known contract v2.
type publishedAlias struct {
	Alias    string `json:"alias"`
	Model    string `json:"model"`
	Provider string `json:"provider"`
	// Pattern is the regular expression the alias resolves with, so a client
	// can tell which concrete models belong to the alias family.
	Pattern string `json:"pattern"`
}

// resolvedAliases lists every alias that currently resolves, sorted by name.
// An unavailable model list publishes none rather than failing the catalogue.
func resolvedAliases(cfg pluginConfig) []publishedAlias {
	models, ok := hostModels.get()
	if !ok {
		return nil
	}
	var out []publishedAlias
	for name, alias := range cfg.familyAliases {
		if target, ok := eligibleAlias(cfg, name, alias, models); ok {
			out = append(out, publishedAlias{Alias: name, Model: target.id, Provider: target.provider, Pattern: alias.pattern.String()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Alias < out[j].Alias })
	return out
}

// routeAlias answers a model route for family aliases, sending the request
// through the built-in provider path so priorities and session affinity apply.
func routeAlias(cfg pluginConfig, requested string) (pluginapi.ModelRouteResponse, bool) {
	target, ok := resolveFamilyAlias(cfg, requested)
	if !ok {
		return pluginapi.ModelRouteResponse{}, false
	}
	return pluginapi.ModelRouteResponse{
		Handled:     true,
		TargetKind:  pluginapi.ModelRouteTargetProvider,
		Target:      target.provider,
		TargetModel: target.id,
		Reason:      "alias " + strings.ToLower(strings.TrimSpace(requested)) + " -> " + target.id,
	}, true
}

type rpcModelRouteRequest struct {
	pluginapi.ModelRouteRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

// unhandledRoute is the precomputed "not mine" answer, so a pass-through
// request costs no encoding either.
var unhandledRoute = func() []byte {
	raw, _ := okEnvelope(pluginapi.ModelRouteResponse{Handled: false})
	return raw
}()

// routeRequestedModel reads RequestedModel from a model.route envelope and
// stops there. Every inference request passes through the router, so the
// body, headers and metadata are never decoded: the host encodes
// RequestedModel ahead of them, and the keys before it are small. Keys are
// matched case-insensitively, as encoding/json does.
func routeRequestedModel(raw []byte) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return "", false
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return "", false
		}
		key, _ := keyTok.(string)
		if strings.EqualFold(key, "RequestedModel") {
			var model string
			if err := dec.Decode(&model); err != nil {
				return "", false
			}
			return model, true
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return "", false
		}
	}
	return "", false
}

// handleModelRoute never fails a request: anything it cannot decide is left
// to the host's normal routing. A name that is not a configured alias costs
// one atomic load and one map lookup: no lock and no host call.
func handleModelRoute(raw []byte) ([]byte, error) {
	st := currentState()
	if st.err != nil {
		return unhandledRoute, nil
	}
	requested, ok := routeRequestedModel(raw)
	if !ok {
		return unhandledRoute, nil
	}
	if resp, ok := routeAlias(st.cfg, requested); ok {
		return okEnvelope(resp)
	}
	return unhandledRoute, nil
}
