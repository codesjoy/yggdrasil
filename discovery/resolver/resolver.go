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

// Package resolver provides a way to resolve application information.
package resolver

import (
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/codesjoy/yggdrasil/v3/internal/configtree"
)

// AttributeAuthority is the optional logical authority for a resolved endpoint.
const AttributeAuthority = "yggdrasil.authority"

// BaseEndpoint is the base endpoint.
type BaseEndpoint struct {
	Address    string         `mapstructure:"address"`
	Protocol   string         `mapstructure:"protocol"`
	Attributes map[string]any `mapstructure:"attributes"`
}

// Name returns the name of the endpoint.
func (be BaseEndpoint) Name() string {
	return fmt.Sprintf("%s/%s", be.Protocol, be.Address)
}

// GetAddress returns the address of the endpoint.
func (be BaseEndpoint) GetAddress() string {
	return be.Address
}

// GetProtocol returns the protocol of the endpoint.
func (be BaseEndpoint) GetProtocol() string {
	return be.Protocol
}

// GetAttributes returns the attributes of the endpoint.
func (be BaseEndpoint) GetAttributes() map[string]any {
	return be.Attributes
}

// BaseState is the base state.
type BaseState struct {
	Attributes map[string]any
	Endpoints  []Endpoint
}

// GetAttributes returns the attributes of the application.
func (bs BaseState) GetAttributes() map[string]any {
	return bs.Attributes
}

// GetEndpoints returns the list of endpoints.
func (bs BaseState) GetEndpoints() []Endpoint {
	return bs.Endpoints
}

// Endpoint is the endpoint of the application.
type Endpoint interface {
	Name() string
	// GetAddress returns the address of the endpoint.
	GetAddress() string
	// GetProtocol returns the protocol of the endpoint.
	GetProtocol() string
	// GetAttributes returns the attributes of the endpoint.
	GetAttributes() map[string]any
}

// State is the state of the application.
type State interface {
	// GetEndpoints returns the list of endpoints.
	GetEndpoints() []Endpoint
	// GetAttributes returns the attributes of the application.
	GetAttributes() map[string]any
}

// Client defines the interface for a client.
type Client interface {
	// UpdateState updates the state of the client.
	UpdateState(state State)
}

// Resolver defines the interface for a resolver.
type Resolver interface {
	// AddWatch add a watch for the given application.
	AddWatch(string, Client) error
	// DelWatch deletes a watch for the given application.
	DelWatch(string, Client) error
	// Type returns the type of the resolver.
	Type() string
}

// ResolveNower is implemented by resolvers that can trigger an immediate
// re-resolution outside the normal watch/update flow.
type ResolveNower interface {
	ResolveNow()
}

const (
	// DefaultResolverName is the default resolver name
	DefaultResolverName = "default"
	// NoResolverType indicates no dynamic resolver should be used
	NoResolverType = ""
)

// Builder is a function that creates a resolver.
type Builder func(name string) (Resolver, error)

// Provider is the capability-oriented resolver provider.
type Provider interface {
	Type() string
	New(name string) (Resolver, error)
}

type provider struct {
	typeName string
	builder  Builder
}

func (p provider) Type() string { return p.typeName }

func (p provider) New(name string) (Resolver, error) { return p.builder(name) }

// NewProvider wraps a resolver builder as a capability provider.
func NewProvider(typeName string, builder Builder) Provider {
	return provider{
		typeName: typeName,
		builder:  builder,
	}
}

// Spec describes a resolver extension envelope.
type Spec struct {
	Type   string         `mapstructure:"type"`
	Config map[string]any `mapstructure:"config"`
}

var (
	resolver   = map[string]Resolver{}
	providers  = map[string]Provider{}
	mu         sync.RWMutex
	specs      = map[string]Spec{}
	generation uint64
	building   = map[string]*resolverBuild{}
)

// ConfigureProviders replaces all resolver providers.
func ConfigureProviders(next []Provider) error {
	target := map[string]Provider{}
	for _, item := range next {
		if item == nil {
			continue
		}
		typeName := item.Type()
		if typeName == "" {
			return errors.New("resolver provider type is empty")
		}
		if _, exists := target[typeName]; exists {
			return fmt.Errorf("duplicate resolver provider for type %q", typeName)
		}
		target[typeName] = item
	}
	mu.Lock()
	providers = target
	resolver = map[string]Resolver{}
	generation++
	building = map[string]*resolverBuild{}
	mu.Unlock()
	return nil
}

// GetProvider returns a resolver provider by type.
func GetProvider(typeName string) Provider {
	mu.RLock()
	defer mu.RUnlock()
	return providers[typeName]
}

// Configure replaces the configured resolver specs.
func Configure(next map[string]Spec) {
	mu.Lock()
	defer mu.Unlock()
	if next == nil {
		next = map[string]Spec{}
	}
	specs = make(map[string]Spec, len(next))
	for name, spec := range next {
		spec.Config = cloneConfig(spec.Config)
		specs[name] = spec
	}
	resolver = map[string]Resolver{}
	generation++
	building = map[string]*resolverBuild{}
}

// CurrentSpec returns the configured resolver spec by name.
func CurrentSpec(name string) Spec {
	mu.RLock()
	defer mu.RUnlock()
	out := specs[name]
	out.Config = cloneConfig(out.Config)
	return out
}

type resolverBuild struct {
	done       chan struct{}
	generation uint64
	value      Resolver
	err        error
}

// Get returns the configured resolver with the given name.
func Get(name string) (Resolver, error) {
	for {
		mu.Lock()
		if value, ok := resolver[name]; ok {
			mu.Unlock()
			return value, nil
		}
		if pending := building[name]; pending != nil {
			mu.Unlock()
			<-pending.done
			mu.RLock()
			current := generation == pending.generation
			mu.RUnlock()
			if current {
				return pending.value, pending.err
			}
			continue
		}
		spec := specs[name]
		if spec.Type == "" {
			mu.Unlock()
			if name == DefaultResolverName {
				return nil, nil
			}
			return nil, fmt.Errorf("not found resolver type, name: %s", name)
		}
		p := providers[spec.Type]
		if p == nil {
			mu.Unlock()
			return nil, fmt.Errorf("not found resolver provider, type: %s", spec.Type)
		}
		pending := &resolverBuild{done: make(chan struct{}), generation: generation}
		building[name] = pending
		mu.Unlock()
		value, err := p.New(name)
		if err != nil {
			if closer, ok := value.(io.Closer); ok {
				_ = closer.Close()
			}
			value = nil
		}
		mu.Lock()
		current := generation == pending.generation
		if current {
			pending.value, pending.err = value, err
			if err == nil {
				resolver[name] = value
			}
			delete(building, name)
		}
		close(pending.done)
		mu.Unlock()
		if current {
			return value, err
		}
		if closer, ok := value.(io.Closer); ok {
			_ = closer.Close()
		}
	}
}

func cloneConfig(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	return configtree.NormalizeMap(value)
}
