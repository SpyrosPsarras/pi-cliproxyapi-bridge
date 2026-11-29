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

type compiledAlias struct {
	name    string
	pattern *regexp.Regexp
}

// compileAliases merges the configured aliases over the built-in ones. An
// empty pattern switches an alias off; an invalid pattern is an error.
func compileAliases(configured map[string]string) (map[string]compiledAlias, error) {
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
	out := make(map[string]compiledAlias, len(merged))
	for name, expr := range merged {
		re, err := regexp.Compile(expr)
		if err != nil {
			return nil, fmt.Errorf("alias %q: %w", name, err)
		}
		out[name] = compiledAlias{name: name, pattern: re}
	}
	return out, nil
}

// registeredModel is one model id offered by one credential provider.
type registeredModel struct {
	provider string
	id       string
}

// resolveAlias picks the highest-version model matching the alias. On equal
// versions the provider earlier in preference wins.
func resolveAlias(alias compiledAlias, models []registeredModel, preference []string) (registeredModel, bool) {
	var best registeredModel
	var bestVersion []int
	found := false
	for _, m := range models {
		groups := alias.pattern.FindStringSubmatch(m.id)
		if groups == nil {
			continue
		}
		version := make([]int, 0, len(groups)-1)
		for _, g := range groups[1:] {
			n, _ := strconv.Atoi(g) // a missing optional component counts as 0
			version = append(version, n)
		}
		cmp := compareVersions(version, bestVersion)
		if !found || cmp > 0 || (cmp == 0 && providerRank(m.provider, preference) < providerRank(best.provider, preference)) {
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

// hostModelCatalog caches host.auth.models so routing never waits on the host
// more than once a minute.
type hostModelCatalog struct {
	mu      sync.Mutex
	models  []registeredModel
	fetched time.Time
	fetch   func() ([]registeredModel, error)
	ttl     time.Duration
}

func (c *hostModelCatalog) get() ([]registeredModel, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.models != nil && time.Since(c.fetched) < c.ttl {
		return c.models, nil
	}
	models, err := c.fetch()
	if err != nil {
		if c.models != nil {
			return c.models, nil // keep serving the last good list
		}
		return nil, err
	}
	c.models, c.fetched = models, time.Now()
	return models, nil
}

var hostModels = &hostModelCatalog{fetch: fetchHostModels, ttl: time.Minute}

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
			id = strings.TrimSpace(id)
			// Registry ids may carry a "provider/" prefix; routing needs the bare name.
			if p, rest, ok := strings.Cut(id, "/"); ok && strings.EqualFold(p, provider) {
				id = rest
			}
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
// currently matches a registered model. A concrete model id is never an alias.
func resolveFamilyAlias(cfg pluginConfig, requested string) (registeredModel, bool) {
	alias, ok := cfg.familyAliases[strings.ToLower(strings.TrimSpace(requested))]
	if !ok {
		return registeredModel{}, false
	}
	models, err := hostModels.get()
	if err != nil {
		return registeredModel{}, false
	}
	return resolveAlias(alias, models, cfg.advanced.ProviderPreference)
}

// publishedAlias is one resolved alias in the well-known contract v2.
type publishedAlias struct {
	Alias    string `json:"alias"`
	Model    string `json:"model"`
	Provider string `json:"provider"`
}

// resolvedAliases lists every alias that currently resolves, sorted by name.
// An unavailable model list publishes none rather than failing the catalogue.
func resolvedAliases(cfg pluginConfig) []publishedAlias {
	models, err := hostModels.get()
	if err != nil {
		return nil
	}
	var out []publishedAlias
	for name, alias := range cfg.familyAliases {
		if target, ok := resolveAlias(alias, models, cfg.advanced.ProviderPreference); ok {
			out = append(out, publishedAlias{Alias: name, Model: target.id, Provider: target.provider})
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
