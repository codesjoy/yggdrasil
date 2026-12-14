// Copyright 2022 The codesjoy Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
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
	"strings"

	"github.com/codesjoy/yggdrasil/v3/module"
)

const (
	activationKindCapability   = "activation.explicit_binding"
	activationKindConfigSource = "activation.config_source"
)

type activationReference struct {
	capability string
	provider   string
	source     string
}

type capabilityProviderKey struct {
	capability uint32
	provider   uint32
}

type candidateCapability struct {
	specID uint32
	name   string
}

type candidateCapabilityRange struct {
	start int
	end   int
}

type candidateActivationIndex struct {
	capabilityOwners      map[capabilityProviderKey]module.Module
	capabilityOwnerGroups map[capabilityProviderKey][]module.Module
	capabilities          []candidateCapability
	capabilitySpecs       []module.CapabilitySpec
	capabilityProviders   []string
	capabilityRanges      map[string]candidateCapabilityRange
	configSourceOwners    map[string][]module.Module
}

func newCandidateActivationIndex(modules []module.Module) candidateActivationIndex {
	capabilityCapacity := len(modules) + len(modules)/4 + 32
	index := candidateActivationIndex{
		capabilityOwners:      make(map[capabilityProviderKey]module.Module),
		capabilityOwnerGroups: nil,
		capabilities:          make([]candidateCapability, 0, capabilityCapacity),
		capabilitySpecs:       make([]module.CapabilitySpec, 0, min(len(modules), 16)),
		capabilityProviders:   make([]string, 0, len(modules)),
		capabilityRanges:      make(map[string]candidateCapabilityRange, len(modules)),
		configSourceOwners:    make(map[string][]module.Module),
	}
	for _, mod := range modules {
		if mod == nil {
			continue
		}
		moduleName := mod.Name()
		if provider, ok := mod.(module.CapabilityProvider); ok {
			moduleCapabilities := provider.Capabilities()
			start := len(index.capabilities)
			for _, capability := range moduleCapabilities {
				specName := strings.TrimSpace(capability.Spec.Name)
				if specName == "" {
					continue
				}
				providerName := strings.TrimSpace(capability.Name)
				if providerName == "" {
					providerName = moduleName
				}
				spec := capability.Spec
				spec.Name = specName
				specID := index.registerCapabilitySpec(spec)
				providerID := index.registerCapabilityProvider(providerName)
				index.appendCapabilityOwner(
					capabilityProviderKey{
						capability: specID,
						provider:   providerID,
					},
					mod,
				)
				index.capabilities = append(index.capabilities, candidateCapability{
					specID: specID,
					name:   providerName,
				})
			}
			if len(index.capabilities) > start {
				slices.SortFunc(index.capabilities[start:], func(
					left, right candidateCapability,
				) int {
					leftSpec := index.capabilitySpecs[left.specID]
					rightSpec := index.capabilitySpecs[right.specID]
					if result := strings.Compare(leftSpec.Name, rightSpec.Name); result != 0 {
						return result
					}
					return strings.Compare(left.name, right.name)
				})
				index.capabilityRanges[moduleName] = candidateCapabilityRange{
					start: start,
					end:   len(index.capabilities),
				}
			}
		}
		if provider, ok := mod.(module.ConfigSourceProvider); ok {
			for kind := range provider.ConfigSourceBuilders() {
				kind = strings.ToLower(strings.TrimSpace(kind))
				if kind == "" {
					continue
				}
				index.configSourceOwners[kind] = appendUniqueModule(
					index.configSourceOwners[kind],
					mod,
				)
			}
		}
	}
	for key, modules := range index.capabilityOwnerGroups {
		sortModules(modules)
		index.capabilityOwnerGroups[key] = modules
	}
	for kind := range index.configSourceOwners {
		sortModules(index.configSourceOwners[kind])
	}
	return index
}

func (index candidateActivationIndex) capabilitiesForModule(
	moduleName string,
) []candidateCapability {
	item, ok := index.capabilityRanges[moduleName]
	if !ok {
		return nil
	}
	return index.capabilities[item.start:item.end]
}

func (index *candidateActivationIndex) appendCapabilityOwner(
	key capabilityProviderKey,
	next module.Module,
) {
	current, exists := index.capabilityOwners[key]
	if !exists {
		index.capabilityOwners[key] = next
		return
	}
	if current.Name() == next.Name() {
		return
	}
	if index.capabilityOwnerGroups == nil {
		index.capabilityOwnerGroups = make(map[capabilityProviderKey][]module.Module)
	}
	group := index.capabilityOwnerGroups[key]
	if len(group) == 0 {
		group = []module.Module{current}
	}
	for _, item := range group {
		if item.Name() == next.Name() {
			index.capabilityOwnerGroups[key] = group
			return
		}
	}
	index.capabilityOwnerGroups[key] = append(group, next)
}

func (index *candidateActivationIndex) registerCapabilitySpec(
	spec module.CapabilitySpec,
) uint32 {
	for specID, current := range index.capabilitySpecs {
		if current.Name != spec.Name ||
			current.Cardinality != spec.Cardinality ||
			current.Type != spec.Type {
			continue
		}
		return uint32(specID)
	}
	index.capabilitySpecs = append(index.capabilitySpecs, spec)
	return uint32(len(index.capabilitySpecs) - 1)
}

func (index *candidateActivationIndex) registerCapabilityProvider(
	name string,
) uint32 {
	for providerID, current := range index.capabilityProviders {
		if current == name {
			return uint32(providerID)
		}
	}
	index.capabilityProviders = append(index.capabilityProviders, name)
	return uint32(len(index.capabilityProviders) - 1)
}

func (index candidateActivationIndex) capabilityProviderKey(
	capability, provider string,
) (capabilityProviderKey, bool) {
	capabilityID := uint32(len(index.capabilitySpecs))
	for specID, spec := range index.capabilitySpecs {
		if spec.Name == capability {
			capabilityID = uint32(specID)
			break
		}
	}
	if capabilityID == uint32(len(index.capabilitySpecs)) {
		return capabilityProviderKey{}, false
	}
	providerID := uint32(len(index.capabilityProviders))
	for currentID, current := range index.capabilityProviders {
		if current == provider {
			providerID = uint32(currentID)
			break
		}
	}
	if providerID == uint32(len(index.capabilityProviders)) {
		return capabilityProviderKey{}, false
	}
	return capabilityProviderKey{
		capability: capabilityID,
		provider:   providerID,
	}, true
}

func appendUniqueModule(items []module.Module, next module.Module) []module.Module {
	for _, item := range items {
		if item.Name() == next.Name() {
			return items
		}
	}
	return append(items, next)
}

func sortModules(modules []module.Module) {
	slices.SortFunc(modules, func(left, right module.Module) int {
		return strings.Compare(left.Name(), right.Name())
	})
}

func (p *planner) activateExplicitReferences(
	enabled map[string]module.Module,
	index candidateActivationIndex,
) error {
	references, err := p.explicitActivationReferences()
	if err != nil {
		return err
	}
	for _, reference := range references {
		if err := p.activateCapabilityReference(
			enabled,
			index,
			reference,
		); err != nil {
			return err
		}
	}
	return p.activateConfigSourceReferences(enabled, index)
}

func (p *planner) explicitActivationReferences() ([]activationReference, error) {
	if err := p.validateForcedDefaultCapabilities(); err != nil {
		return nil, err
	}
	forced := map[string]activationReference{}
	for capability, provider := range p.configOverrides.ForcedDefaults {
		if isDefaultSelectable(capability) {
			forced[capability] = activationReference{
				capability: capability,
				provider:   provider,
				source:     "config_override",
			}
		}
	}
	for capability, provider := range p.codeOverrides.ForcedDefaults {
		if isDefaultSelectable(capability) {
			forced[capability] = activationReference{
				capability: capability,
				provider:   provider,
				source:     "code_override",
			}
		}
	}

	references := make([]activationReference, 0)
	for capability, providers := range p.input.Resolved.DeclaredCapabilityBindings {
		if _, overridden := forced[capability]; overridden {
			continue
		}
		for _, provider := range providers {
			references = append(references, activationReference{
				capability: capability,
				provider:   provider,
				source:     "explicit_config",
			})
		}
	}
	for _, reference := range forced {
		references = append(references, reference)
	}
	chainReferences, err := p.explicitChainActivationReferences()
	if err != nil {
		return nil, err
	}
	references = append(references, chainReferences...)
	return canonicalActivationReferences(references), nil
}

func (p *planner) validateForcedDefaultCapabilities() error {
	for _, overrides := range []struct {
		source   string
		defaults map[string]string
	}{
		{source: "config_override", defaults: p.configOverrides.ForcedDefaults},
		{source: "code_override", defaults: p.codeOverrides.ForcedDefaults},
	} {
		for _, capability := range sortedKeys(overrides.defaults) {
			if isDefaultSelectable(capability) {
				continue
			}
			return newError(
				ErrUnknownExplicitBinding,
				stagePlan,
				fmt.Sprintf(
					"forced default capability %q is not default-selectable",
					capability,
				),
				nil,
				map[string]string{
					"capability": capability,
					"source":     overrides.source,
				},
			)
		}
	}
	return nil
}

func (p *planner) explicitChainActivationReferences() ([]activationReference, error) {
	references := make([]activationReference, 0)
	for _, declaration := range chainDeclarations {
		selection := p.explicitChain(declaration.path)
		if selection.err != nil {
			return nil, selection.err
		}
		if selection.selected {
			references = appendActivationItems(references, declaration.capability,
				selection.chain.Items, selection.source)
		}
	}
	return references, nil
}

func appendActivationItems(
	references []activationReference,
	capability string,
	items []string,
	source string,
) []activationReference {
	for _, item := range items {
		references = append(references, activationReference{
			capability: capability,
			provider:   item,
			source:     source,
		})
	}
	return references
}

func canonicalActivationReferences(
	references []activationReference,
) []activationReference {
	out := make([]activationReference, 0, len(references))
	seen := map[activationReference]struct{}{}
	for _, reference := range references {
		reference.capability = strings.TrimSpace(reference.capability)
		reference.provider = strings.TrimSpace(reference.provider)
		reference.source = strings.TrimSpace(reference.source)
		if reference.capability == "" || reference.provider == "" {
			continue
		}
		if _, ok := seen[reference]; ok {
			continue
		}
		seen[reference] = struct{}{}
		out = append(out, reference)
	}
	slices.SortFunc(out, func(left, right activationReference) int {
		if result := strings.Compare(left.capability, right.capability); result != 0 {
			return result
		}
		if result := strings.Compare(left.provider, right.provider); result != 0 {
			return result
		}
		return strings.Compare(left.source, right.source)
	})
	return out
}

func (p *planner) activateCapabilityReference(
	enabled map[string]module.Module,
	index candidateActivationIndex,
	reference activationReference,
) error {
	key, known := index.capabilityProviderKey(
		reference.capability,
		reference.provider,
	)
	owners := index.capabilityOwnerGroups[key]
	mod := index.capabilityOwners[key]
	if !known || (len(owners) == 0 && mod == nil) {
		return newError(
			ErrUnknownExplicitBinding,
			stagePlan,
			fmt.Sprintf(
				"capability %q provider %q has no registered module candidate",
				reference.capability,
				reference.provider,
			),
			nil,
			map[string]string{
				"capability": reference.capability,
				"provider":   reference.provider,
				"source":     reference.source,
			},
		)
	}

	if len(owners) == 0 {
		if p.moduleDisabled(mod.Name()) {
			return p.activationDisabledError([]module.Module{mod}, reference)
		}
		if _, active := enabled[mod.Name()]; active {
			return nil
		}
		reason := fmt.Sprintf(
			"enabled by %s capability %q provider %q",
			reference.source,
			reference.capability,
			reference.provider,
		)
		p.enableActivatedModule(
			enabled,
			mod,
			activationKindCapability,
			reference.capability+"="+reference.provider,
			reference.source,
			reason,
		)
		return nil
	}

	if disabled := p.disabledOwners(owners); len(disabled) > 0 {
		return p.activationDisabledError(disabled, reference)
	}
	eligible := p.eligibleOwners(owners)
	switch len(eligible) {
	case 0:
		return p.activationDisabledError(owners, reference)
	case 1:
		mod := eligible[0]
		if _, active := enabled[mod.Name()]; active {
			return nil
		}
		reason := fmt.Sprintf(
			"enabled by %s capability %q provider %q",
			reference.source,
			reference.capability,
			reference.provider,
		)
		p.enableActivatedModule(
			enabled,
			mod,
			activationKindCapability,
			reference.capability+"="+reference.provider,
			reference.source,
			reason,
		)
		return nil
	default:
		return p.ambiguousActivationError(
			eligible,
			reference.capability,
			reference.provider,
			reference.source,
		)
	}
}

func (p *planner) activateConfigSourceReferences(
	enabled map[string]module.Module,
	index candidateActivationIndex,
) error {
	direct := map[string]struct{}{}
	for _, kind := range p.input.DirectConfigSourceKinds {
		kind = strings.ToLower(strings.TrimSpace(kind))
		if kind != "" {
			direct[kind] = struct{}{}
		}
	}
	kinds := append([]string(nil), p.input.ConfigSourceKinds...)
	for index, kind := range kinds {
		kinds[index] = strings.ToLower(strings.TrimSpace(kind))
	}
	slices.Sort(kinds)
	kinds = slices.Compact(kinds)
	for _, kind := range kinds {
		if kind == "" {
			continue
		}
		if _, ok := direct[kind]; ok {
			continue
		}
		if isBuiltinConfigSourceKind(kind) {
			continue
		}
		owners := index.configSourceOwners[kind]
		if len(owners) == 0 {
			continue
		}
		if disabled := p.disabledOwners(owners); len(disabled) > 0 {
			return p.activationDisabledError(disabled, activationReference{
				capability: "config.source",
				provider:   kind,
				source:     "explicit_config",
			})
		}
		eligible := p.eligibleOwners(owners)
		switch len(eligible) {
		case 0:
			return p.activationDisabledError(owners, activationReference{
				capability: "config.source",
				provider:   kind,
				source:     "explicit_config",
			})
		case 1:
			mod := eligible[0]
			if _, active := enabled[mod.Name()]; active {
				continue
			}
			p.enableActivatedModule(
				enabled,
				mod,
				activationKindConfigSource,
				kind,
				"explicit_config",
				fmt.Sprintf(
					"enabled by explicit_config config source kind %q",
					kind,
				),
			)
		default:
			return p.ambiguousActivationError(
				eligible,
				"config.source",
				kind,
				"explicit_config",
			)
		}
	}
	return nil
}

func (p *planner) disabledOwners(owners []module.Module) []module.Module {
	disabled := make([]module.Module, 0, len(owners))
	for _, mod := range owners {
		if p.moduleDisabled(mod.Name()) {
			disabled = append(disabled, mod)
		}
	}
	return disabled
}

func (p *planner) eligibleOwners(owners []module.Module) []module.Module {
	eligible := make([]module.Module, 0, len(owners))
	for _, mod := range owners {
		if p.moduleDisabled(mod.Name()) {
			continue
		}
		eligible = append(eligible, mod)
	}
	return eligible
}

func (p *planner) moduleDisabled(name string) bool {
	return isDisabledModule(name, p.configOverrides, p.codeOverrides)
}

func (p *planner) activationDisabledError(
	owners []module.Module,
	reference activationReference,
) error {
	names := moduleNames(owners)
	moduleName := ""
	if len(names) > 0 {
		moduleName = names[0]
	}
	disabledSources := p.disabledModuleSources(names)
	return newError(
		ErrConflictingOverride,
		stagePlan,
		fmt.Sprintf(
			"module %q is disabled but explicitly selected by %s",
			moduleName,
			activationReferenceLabel(reference),
		),
		nil,
		map[string]string{
			"module":      moduleName,
			"modules":     strings.Join(names, ","),
			"capability":  reference.capability,
			"provider":    reference.provider,
			"source":      strings.Join(disabledSources, ","),
			"selected_by": reference.source,
		},
	)
}

func (p *planner) disabledModuleSources(names []string) []string {
	configDisabled := false
	codeDisabled := false
	for _, name := range names {
		if _, ok := p.configOverrides.DisabledModules[name]; ok {
			configDisabled = true
		}
		if _, ok := p.codeOverrides.DisabledModules[name]; ok {
			codeDisabled = true
		}
	}
	sources := make([]string, 0, 2)
	if configDisabled {
		sources = append(sources, "config_override")
	}
	if codeDisabled {
		sources = append(sources, "code_override")
	}
	return sources
}

func (p *planner) ambiguousActivationError(
	owners []module.Module,
	capability string,
	provider string,
	source string,
) error {
	names := moduleNames(owners)
	return newError(
		ErrAmbiguousModuleActivation,
		stagePlan,
		fmt.Sprintf(
			"%s %q is provided by multiple module candidates %v",
			capability,
			provider,
			names,
		),
		nil,
		map[string]string{
			"capability": capability,
			"provider":   provider,
			"modules":    strings.Join(names, ","),
			"source":     source,
		},
	)
}

func activationReferenceLabel(reference activationReference) string {
	if reference.capability == "" {
		return "configuration"
	}
	if reference.capability == "config.source" {
		return fmt.Sprintf("config source kind %q", reference.provider)
	}
	return fmt.Sprintf(
		"capability %q provider %q",
		reference.capability,
		reference.provider,
	)
}

func moduleNames(modules []module.Module) []string {
	names := make([]string, 0, len(modules))
	for _, mod := range modules {
		names = append(names, mod.Name())
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (p *planner) enableActivatedModule(
	enabled map[string]module.Module,
	mod module.Module,
	kind string,
	value string,
	source string,
	reason string,
) {
	if _, exists := enabled[mod.Name()]; exists {
		return
	}
	enabled[mod.Name()] = mod
	if auto, ok := mod.(module.AutoDescribed); ok {
		if _, exists := p.autoModules[mod.Name()]; !exists {
			p.autoModules[mod.Name()] = autoModuleState{spec: auto.AutoSpec()}
		}
	}
	p.addModuleReason(mod.Name(), reason)
	p.decisions = append(p.decisions, Decision{
		Kind:   kind,
		Target: mod.Name(),
		Value:  value,
		Source: source,
		Reason: reason,
		Stage:  stagePlan,
	})
}

func (p *planner) addModuleReason(name string, reason string) {
	reason = strings.TrimSpace(reason)
	if name == "" || reason == "" {
		return
	}
	for _, existing := range p.moduleReasons[name] {
		if existing == reason {
			return
		}
	}
	p.moduleReasons[name] = append(p.moduleReasons[name], reason)
}

func isBuiltinConfigSourceKind(kind string) bool {
	switch kind {
	case "file", "env", "flag":
		return true
	default:
		return false
	}
}

func cloneBindings(in map[string][]string) map[string][]string {
	if len(in) == 0 {
		return map[string][]string{}
	}
	out := make(map[string][]string, len(in))
	for key, values := range in {
		out[key] = append([]string(nil), values...)
	}
	return out
}
