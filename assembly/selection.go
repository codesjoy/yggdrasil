// Copyright 2022 The codesjoy Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package assembly

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/codesjoy/yggdrasil/v3/capabilities"
	"github.com/codesjoy/yggdrasil/v3/config"
	"github.com/codesjoy/yggdrasil/v3/internal/settings"
	"github.com/codesjoy/yggdrasil/v3/module"
)

const (
	stagePlan = "plan"
)

var (
	capLoggerHandler = capabilities.LoggerHandlerSpec.Name
	capLoggerWriter  = capabilities.LoggerWriterSpec.Name
	capTracer        = capabilities.TracerProviderSpec.Name
	capMeter         = capabilities.MeterProviderSpec.Name
	capStatsHandler  = capabilities.StatsHandlerSpec.Name
	capMarshaler     = capabilities.MarshalerSchemeSpec.Name
	capServerTrans   = capabilities.TransportServerProviderSpec.Name
	capClientTrans   = capabilities.TransportClientProviderSpec.Name
	capUnaryServer   = capabilities.UnaryServerInterceptorSpec.Name
	capStreamServer  = capabilities.StreamServerInterceptorSpec.Name
	capUnaryClient   = capabilities.UnaryClientInterceptorSpec.Name
	capStreamClient  = capabilities.StreamClientInterceptorSpec.Name
	capRESTMW        = capabilities.RESTMiddlewareSpec.Name
	capRegistry      = capabilities.RegistryProviderSpec.Name
	capResolver      = capabilities.ResolverProviderSpec.Name
	capBalancer      = capabilities.BalancerProviderSpec.Name

	chainUnaryServer  = capUnaryServer
	chainStreamServer = capStreamServer
	chainUnaryClient  = capUnaryClient
	chainStreamClient = capStreamClient
	chainRESTAll      = "middleware.rest_all"
	chainRESTRPC      = "middleware.rest_rpc"
	chainRESTWeb      = "middleware.rest_web"
)

var requiredModules = map[string]struct{}{
	"foundation.capabilities":   {},
	"connectivity.capabilities": {},
	"foundation.runtime":        {},
	"connectivity.runtime":      {},
}

var frameworkModules = map[string]struct{}{
	"foundation.capabilities":   {},
	"connectivity.capabilities": {},
	"foundation.runtime":        {},
	"connectivity.runtime":      {},
	"observability.stats.otel":  {},
}

var businessInputPaths = []string{
	"yggdrasil.clients",
	"yggdrasil.discovery",
	"yggdrasil.extensions",
	"yggdrasil.observability",
	"yggdrasil.server",
	"yggdrasil.transports",
}

var (
	builtInPlannerRegistry = sync.OnceValue(newDefaultPlannerRegistry)
	splitPathCache         sync.Map
)

type templateSelection struct {
	Name    string
	Version string
}

type modeDefinition struct {
	Name      string
	Profile   string
	Bundle    string
	Defaults  map[string]string
	Templates map[string]templateSelection
}

type plannerRegistry struct {
	modes     map[string]modeDefinition
	templates map[string]Template
}

type moduleDefaultCandidate struct {
	Module   string
	Provider string
	Source   string
	Score    int
}

func newDefaultPlannerRegistry() plannerRegistry {
	registry := plannerRegistry{
		modes:     map[string]modeDefinition{},
		templates: map[string]Template{},
	}
	registry.registerBuiltInTemplates()
	registry.registerBuiltInModes()
	return registry
}

func (r plannerRegistry) mode(name string) (modeDefinition, bool) {
	mode, ok := r.modes[name]
	return mode, ok
}

func (r plannerRegistry) template(name, version string) (Template, bool) {
	template, ok := r.templates[templateKey(name, version)]
	return template, ok
}

func (r plannerRegistry) registerMode(def modeDefinition) {
	if def.Name == "" {
		return
	}
	r.modes[def.Name] = def
}

func (r plannerRegistry) registerTemplate(template Template) {
	if template.Name == "" || template.Version == "" {
		return
	}
	r.templates[templateKey(template.Name, template.Version)] = template
}

func (r plannerRegistry) registerBuiltInModes() {
	r.registerMode(modeDefinition{
		Name:    "dev",
		Profile: "dev",
		Bundle:  "server-basic",
		Defaults: map[string]string{
			capLoggerHandler: "text",
			capLoggerWriter:  "console",
			capRegistry:      "multi_registry",
		},
		Templates: defaultObservableTemplates(true),
	})
	r.registerMode(modeDefinition{
		Name:    "prod-grpc",
		Profile: "prod",
		Bundle:  "grpc-server",
		Defaults: map[string]string{
			capLoggerHandler: "json",
			capLoggerWriter:  "console",
			capTracer:        "otel",
			capMeter:         "otel",
			capRegistry:      "multi_registry",
		},
		Templates: defaultObservableTemplates(false),
	})
	r.registerMode(modeDefinition{
		Name:    "prod-http-gateway",
		Profile: "prod",
		Bundle:  "http-gateway",
		Defaults: map[string]string{
			capLoggerHandler: "json",
			capLoggerWriter:  "console",
			capTracer:        "otel",
			capMeter:         "otel",
			capRegistry:      "multi_registry",
		},
		Templates: defaultObservableTemplates(true),
	})
}

func (r plannerRegistry) registerBuiltInTemplates() {
	r.registerTemplate(Template{
		Name:    "default-observable",
		Version: "v1",
		Items:   []string{"logging"},
	})
	r.registerTemplate(Template{
		Name:    "default-client-safe",
		Version: "v1",
		Items:   []string{"logging"},
	})
	r.registerTemplate(Template{
		Name:    "default-rest-observable",
		Version: "v1",
		Items:   []string{"logger"},
	})
}

func defaultObservableTemplates(includeREST bool) map[string]templateSelection {
	templates := map[string]templateSelection{
		chainUnaryServer:  {Name: "default-observable", Version: "v1"},
		chainStreamServer: {Name: "default-observable", Version: "v1"},
		chainUnaryClient:  {Name: "default-client-safe", Version: "v1"},
		chainStreamClient: {Name: "default-client-safe", Version: "v1"},
	}
	if includeREST {
		templates[chainRESTAll] = templateSelection{Name: "default-rest-observable", Version: "v1"}
	}
	return templates
}

func (p *planner) resolveDefaults() error {
	for _, declaration := range defaultDeclarations {
		capability := declaration.capability
		value, source, err := p.selectDefault(capability)
		if err != nil {
			return err
		}
		if value == "" {
			continue
		}
		p.selectedDefaults[capability] = value
		p.defaultSources[capability] = source
		p.decisions = append(p.decisions, Decision{
			Kind:   "default",
			Target: capability,
			Value:  value,
			Source: source,
			Reason: "selected capability default",
			Stage:  stagePlan,
		})
	}
	return nil
}

func (p *planner) selectDefault(capability string) (string, string, error) {
	if forced, ok := p.codeOverrides.ForcedDefaults[capability]; ok {
		if err := p.requireProvider(capability, forced); err != nil {
			return "", "", err
		}
		p.decisions = append(p.decisions, Decision{
			Kind:   "override.force_default",
			Target: capability,
			Value:  forced,
			Source: "code_override",
			Reason: "forced default",
			Stage:  stagePlan,
		})
		return forced, "code_override", nil
	}
	if forced, ok := p.configOverrides.ForcedDefaults[capability]; ok {
		if err := p.requireProvider(capability, forced); err != nil {
			return "", "", err
		}
		p.decisions = append(p.decisions, Decision{
			Kind:   "override.force_default",
			Target: capability,
			Value:  forced,
			Source: "config_override",
			Reason: "forced default",
			Stage:  stagePlan,
		})
		return forced, "config_override", nil
	}

	if explicit, ok := explicitDefaultValue(p.input.Resolved, p.input.Snapshot, capability); ok {
		if err := p.requireProvider(capability, explicit); err != nil {
			return "", "", err
		}
		return explicit, "explicit_config", nil
	}

	if _, disabled := p.codeOverrides.DisabledAuto[capability]; !disabled {
		if _, disabled = p.configOverrides.DisabledAuto[capability]; !disabled {
			if preferred, ok := p.mode.Defaults[capability]; ok {
				if providerAvailable(p.availableProviders[capability], preferred) {
					return preferred, "mode:" + p.mode.Name, nil
				}
			}
			// Inline logging can activate a module solely for Logs. Its other
			// signal builders do not imply that those signals should be exported.
			if p.input.Resolved.Logging.Outputs != nil &&
				(capability == capTracer || capability == capMeter) {
				return "", "", nil
			}
			if fallback, source, candidates, err := p.selectModuleFallbackDefault(
				capability,
			); err != nil {
				return "", "", err
			} else if fallback != "" {
				p.defaultCandidates[capability] = candidates
				return fallback, source, nil
			}
			if fallback, ok := fallbackDefault(capability, p.availableProviders[capability]); ok {
				return fallback, "fallback", nil
			}
			if len(p.availableProviders[capability]) > 1 && isDefaultSelectable(capability) {
				return "", "", newError(
					ErrAmbiguousDefault,
					stagePlan,
					fmt.Sprintf(
						"capability %q has multiple candidates %v and no deterministic default",
						capability,
						p.availableProviders[capability],
					),
					nil,
					map[string]string{"capability": capability},
				)
			}
		}
	}
	return "", "", nil
}

func (p *planner) selectModuleFallbackDefault(
	capability string,
) (string, string, []DefaultCandidate, error) {
	rawCandidates := p.moduleDefaultCandidates(capability)
	if len(rawCandidates) == 0 {
		return "", "", nil, nil
	}
	sort.Slice(rawCandidates, func(i, j int) bool {
		if rawCandidates[i].Score != rawCandidates[j].Score {
			return rawCandidates[i].Score > rawCandidates[j].Score
		}
		if rawCandidates[i].Module != rawCandidates[j].Module {
			return rawCandidates[i].Module < rawCandidates[j].Module
		}
		return rawCandidates[i].Provider < rawCandidates[j].Provider
	})
	candidates := make([]DefaultCandidate, 0, len(rawCandidates))
	for _, item := range rawCandidates {
		candidates = append(candidates, DefaultCandidate{
			Module:   item.Module,
			Provider: item.Provider,
			Source:   item.Source,
			Score:    item.Score,
		})
	}
	if len(rawCandidates) > 1 && rawCandidates[0].Score == rawCandidates[1].Score {
		return "", "", candidates, newError(
			ErrAmbiguousDefault,
			stagePlan,
			fmt.Sprintf("capability %q has ambiguous module fallback defaults", capability),
			nil,
			map[string]string{"capability": capability},
		)
	}
	candidates[0].Selected = true
	return rawCandidates[0].Provider, rawCandidates[0].Source, candidates, nil
}

func (p *planner) moduleDefaultCandidates(capability string) []moduleDefaultCandidate {
	if !isDefaultSelectable(capability) {
		return nil
	}
	providers := make([]moduleDefaultCandidate, 0)
	for _, mod := range p.modules {
		state, ok := p.autoModules[mod.Name()]
		if !ok {
			continue
		}
		if state.spec.DefaultPolicy == nil ||
			!defaultPolicyMatches(state.spec.DefaultPolicy, p.mode.Profile) {
			continue
		}
		name, ok := p.uniqueCapabilityProviderName(mod, capability)
		if !ok || !providerAvailable(p.availableProviders[capability], name) {
			continue
		}
		providers = append(providers, moduleDefaultCandidate{
			Module:   mod.Name(),
			Provider: name,
			Source:   "module_fallback",
			Score:    state.spec.DefaultPolicy.Score,
		})
	}
	return providers
}

func defaultPolicyMatches(policy *module.DefaultPolicy, profile string) bool {
	if policy == nil || len(policy.Profiles) == 0 || profile == "" {
		return true
	}
	for _, item := range policy.Profiles {
		if strings.TrimSpace(item) == profile {
			return true
		}
	}
	return false
}

func (p *planner) uniqueCapabilityProviderName(
	mod module.Module,
	capability string,
) (string, bool) {
	var providerName string
	for _, item := range p.activationIndex.capabilitiesForModule(mod.Name()) {
		if p.activationIndex.capabilitySpecs[item.specID].Name != capability {
			continue
		}
		if providerName != "" && providerName != item.name {
			return "", false
		}
		providerName = item.name
	}
	return providerName, providerName != ""
}

func capabilityConfigPaths(capability string) []string {
	for _, declaration := range defaultDeclarations {
		if declaration.capability == capability {
			return declaration.paths
		}
	}
	return nil
}

func fallbackDefault(capability string, available []string) (string, bool) {
	var preferred []string
	for _, declaration := range defaultDeclarations {
		if declaration.capability == capability {
			preferred = declaration.preferred
			break
		}
	}
	for _, candidate := range preferred {
		if providerAvailable(available, candidate) {
			return candidate, true
		}
	}
	switch len(available) {
	case 0:
		return "", false
	case 1:
		return available[0], true
	default:
		return "", false
	}
}

func providerAvailable(available []string, target string) bool {
	return slices.Contains(available, target)
}

func (p *planner) requireProvider(capability, name string) error {
	if name == "" {
		return nil
	}
	available := p.availableProviders[capability]
	if providerAvailable(available, name) {
		return nil
	}
	if len(available) > 1 && isDefaultSelectable(capability) {
		return newError(
			ErrAmbiguousDefault,
			stagePlan,
			fmt.Sprintf(
				"capability %q has no deterministic default among %v",
				capability,
				available,
			),
			nil,
			map[string]string{"capability": capability},
		)
	}
	return newError(
		ErrUnknownExplicitBinding,
		stagePlan,
		fmt.Sprintf("capability %q provider %q is not available", capability, name),
		nil,
		map[string]string{"capability": capability, "provider": name},
	)
}

func isDefaultSelectable(capability string) bool {
	return len(capabilityConfigPaths(capability)) != 0
}

func (p *planner) resolveChains() error {
	for _, declaration := range chainDeclarations {
		path := declaration.path
		chain, source, err := p.selectChain(path)
		if err != nil {
			return err
		}
		if len(chain.Items) == 0 && chain.Template == "" && chain.Version == "" {
			continue
		}
		p.selectedChains[path] = chain
		p.chainSources[path] = source
		p.decisions = append(p.decisions, Decision{
			Kind:   "chain",
			Target: path,
			Value:  strings.Join(chain.Items, ","),
			Source: source,
			Reason: "resolved chain selection",
			Stage:  stagePlan,
		})
	}
	return nil
}

func (p *planner) selectChain(path string) (Chain, string, error) {
	selection := p.explicitChain(path)
	if selection.err != nil {
		return Chain{}, "", selection.err
	}
	if selection.selected {
		if err := p.validateChainItems(path, selection.chain.Items); err != nil {
			return Chain{}, "", err
		}
		return selection.chain, selection.source, nil
	}

	if _, disabled := p.codeOverrides.DisabledAuto[path]; !disabled {
		if _, disabled = p.configOverrides.DisabledAuto[path]; !disabled {
			if template, ok := p.mode.Templates[path]; ok {
				return p.expandTemplate(path, template, "mode:"+p.mode.Name)
			}
		}
	}
	return Chain{}, "", nil
}

func (p *planner) expandTemplate(
	path string,
	selection templateSelection,
	source string,
) (Chain, string, error) {
	template, err := p.lookupTemplate(path, selection)
	if err != nil {
		return Chain{}, "", err
	}
	if err := p.validateChainItems(path, template.Items); err != nil {
		return Chain{}, "", err
	}
	return Chain{
		Template: template.Name,
		Version:  template.Version,
		Items:    append([]string(nil), template.Items...),
	}, source, nil
}

func (p *planner) lookupTemplate(
	path string,
	selection templateSelection,
) (Template, error) {
	template, ok := p.registry.template(selection.Name, selection.Version)
	if !ok {
		if selection.Version == "" {
			return Template{}, newError(
				ErrTemplateVersionNotFound,
				stagePlan,
				fmt.Sprintf("template %q requires one version", selection.Name),
				nil,
				map[string]string{"path": path, "template": selection.Name},
			)
		}
		return Template{}, newError(
			ErrUnknownTemplate,
			stagePlan,
			fmt.Sprintf("template %q version %q not found", selection.Name, selection.Version),
			nil,
			map[string]string{
				"path":     path,
				"template": selection.Name,
				"version":  selection.Version,
			},
		)
	}
	return template, nil
}

func (p *planner) validateChainItems(path string, items []string) error {
	specName := capabilityForChain(path)
	for _, item := range items {
		if err := p.requireProvider(specName, item); err != nil {
			return err
		}
	}
	return nil
}

func chainConfigPaths(path string) []string {
	for _, declaration := range chainDeclarations {
		if declaration.path == path {
			return declaration.paths
		}
	}
	return nil
}

func extensionTemplateConfigPath(path string) string {
	paths := chainConfigPaths(path)
	if len(paths) == 0 {
		return ""
	}
	return paths[len(paths)-1]
}

func capabilityForChain(path string) string {
	for _, declaration := range chainDeclarations {
		if declaration.path == path {
			return declaration.capability
		}
	}
	return path
}

func explicitDefaultValue(
	resolved settings.Resolved, snap config.Snapshot, capability string,
) (string, bool) {
	for _, declaration := range defaultDeclarations {
		if declaration.capability != capability {
			continue
		}
		if !pathExists(snap, declaration.paths[0]) {
			return "", false
		}
		value := declaration.value(resolved)
		return value, value != ""
	}
	return "", false
}

func explicitChainValue(
	resolved settings.Resolved, snap config.Snapshot, path string,
) ([]string, bool) {
	for _, declaration := range chainDeclarations {
		if declaration.path != path {
			continue
		}
		items, available := declaration.items(resolved)
		if !available {
			return nil, false
		}
		for _, configPath := range declaration.paths {
			if isExplicitOrderListPath(snap, configPath) {
				return append([]string(nil), items...), true
			}
		}
	}
	return nil, false
}

func explicitTemplateValue(snap config.Snapshot, path string) (templateSelection, bool, error) {
	configPath := extensionTemplateConfigPath(path)
	if configPath == "" {
		return templateSelection{}, false, nil
	}
	section := snap.Section(cachedSplitDotPath(configPath)...)
	if section.Empty() {
		return templateSelection{}, false, nil
	}
	switch value := section.Value().(type) {
	case string:
		name, version := parseTemplateReference(value)
		if name == "" {
			return templateSelection{}, false, nil
		}
		if version == "" {
			return templateSelection{}, false, newError(
				ErrTemplateVersionNotFound,
				stagePlan,
				fmt.Sprintf("template %q requires one version", name),
				nil,
				map[string]string{"path": path, "template": name},
			)
		}
		return templateSelection{Name: name, Version: version}, true, nil
	case map[string]any:
		rawTemplate, _ := value["template"].(string)
		rawVersion, _ := value["version"].(string)
		template := strings.TrimSpace(rawTemplate)
		version := strings.TrimSpace(rawVersion)
		if template == "" && version == "" {
			return templateSelection{}, false, nil
		}
		if version == "" {
			return templateSelection{}, false, newError(
				ErrTemplateVersionNotFound,
				stagePlan,
				fmt.Sprintf("template %q requires one version", template),
				nil,
				map[string]string{"path": path, "template": template},
			)
		}
		return templateSelection{Name: template, Version: version}, true, nil
	default:
		return templateSelection{}, false, nil
	}
}

func isExplicitOrderListPath(snap config.Snapshot, dotPath string) bool {
	section := snap.Section(cachedSplitDotPath(dotPath)...)
	if section.Empty() {
		return false
	}
	switch section.Value().(type) {
	case []any, []string:
		return true
	default:
		return false
	}
}

func parseTemplateReference(raw string) (string, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	name, version, ok := strings.Cut(raw, "@")
	if !ok {
		return raw, ""
	}
	return strings.TrimSpace(name), strings.TrimSpace(version)
}

func templateKey(name, version string) string {
	return name + "@" + version
}

func pathExists(snap config.Snapshot, dotPath string) bool {
	return !snap.Section(cachedSplitDotPath(dotPath)...).Empty()
}

func cachedSplitDotPath(path string) []string {
	if cached, ok := splitPathCache.Load(path); ok {
		return cached.([]string)
	}
	parts := splitDotPath(path)
	actual, _ := splitPathCache.LoadOrStore(path, parts)
	return actual.([]string)
}

func splitDotPath(path string) []string {
	raw := strings.Split(path, ".")
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		out = append(out, item)
	}
	return out
}

func normalizedHandlerType(typeName string) string {
	if typeName == "console" {
		return "text"
	}
	return typeName
}

type explicitChainSelection struct {
	chain    Chain
	source   string
	selected bool
	err      error
}

// Activation and final selection share the same precedence and template expansion.
func (p *planner) explicitChain(path string) explicitChainSelection {
	if selection, ok := p.explicitChains[path]; ok {
		return selection
	}
	if p.explicitChains == nil {
		p.explicitChains = make(map[string]explicitChainSelection)
	}
	var selection explicitChainSelection
	template, forced := p.codeOverrides.ForcedTemplates[path]
	source := "code_override"
	if !forced {
		template, forced = p.configOverrides.ForcedTemplates[path]
		source = "config_override"
	}
	if !forced {
		source = "explicit_config"
		template, forced, selection.err = explicitTemplateValue(p.input.Snapshot, path)
	}
	if selection.err == nil && forced {
		expanded, err := p.lookupTemplate(path, template)
		selection = explicitChainSelection{
			chain: Chain{
				Template: expanded.Name, Version: expanded.Version,
				Items: append([]string(nil), expanded.Items...),
			},
			source: source, selected: true, err: err,
		}
	} else if selection.err == nil {
		items, ok := explicitChainValue(p.input.Resolved, p.input.Snapshot, path)
		selection = explicitChainSelection{
			chain: Chain{Items: items}, source: source, selected: ok,
		}
	}
	p.explicitChains[path] = selection
	return selection
}
