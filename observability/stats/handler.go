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

package stats

import (
	"context"
	"log/slog"
	"strings"
	"sync"

	"github.com/codesjoy/yggdrasil/v3/internal/configtree"
)

var (
	mu             sync.RWMutex
	handlerBuilder = map[string]HandlerBuilder{}
	generation     *handlerGeneration

	// NoOpHandler is a no-op handler.
	NoOpHandler Handler = &noopHandler{}
)

type handlerGeneration struct {
	settings               Settings
	builders               map[string]HandlerBuilder
	serverOnce, clientOnce sync.Once
	server, client         Handler
}

type noopHandler struct{}

func (*noopHandler) TagRPC(ctx context.Context, _ RPCTagInfo) context.Context      { return ctx }
func (*noopHandler) HandleRPC(context.Context, RPCStats)                           {}
func (*noopHandler) TagChannel(ctx context.Context, _ ChanTagInfo) context.Context { return ctx }
func (*noopHandler) HandleChannel(context.Context, ChanStats)                      {}
func (*noopHandler) isNoOpHandler()                                                {}

// IsNoOpHandler reports whether handler is the framework's built-in no-op handler.
func IsNoOpHandler(handler Handler) bool {
	if handler == nil {
		return true
	}
	_, ok := handler.(interface{ isNoOpHandler() })
	return ok
}

func currentGeneration() *handlerGeneration {
	mu.Lock()
	defer mu.Unlock()
	if generation == nil {
		builders := make(map[string]HandlerBuilder, len(handlerBuilder))
		for name, builder := range handlerBuilder {
			builders[name] = builder
		}
		generation = &handlerGeneration{settings: settingsV, builders: builders}
	}
	return generation
}

// RegisterHandlerBuilder registers a HandlerBuilder.
func RegisterHandlerBuilder(name string, builder HandlerBuilder) {
	mu.Lock()
	defer mu.Unlock()
	handlerBuilder[name] = builder
	generation = nil
}

// ConfigureHandlerBuilders replaces all handler builders and resets cached chains.
func ConfigureHandlerBuilders(builders map[string]HandlerBuilder) {
	mu.Lock()
	defer mu.Unlock()
	next := make(map[string]HandlerBuilder, len(builders))
	for name, builder := range builders {
		next[name] = builder
	}
	handlerBuilder = next
	generation = nil
}

// GetHandlerBuilder gets a HandlerBuilder by name.
func GetHandlerBuilder(name string) HandlerBuilder {
	mu.Lock()
	defer mu.Unlock()
	builder, ok := handlerBuilder[name]
	if !ok {
		return nil
	}
	return builder
}

// Handler defines the interface to handle stats.
type Handler interface {
	// TagRPC can attach some information to the given context.
	// The context used for the rest lifetime of the RPC will be derived from
	// the returned context.
	TagRPC(context.Context, RPCTagInfo) context.Context
	// HandleRPC processes the RPC stats.
	HandleRPC(context.Context, RPCStats)

	// TagChannel can attach some information to the given context.
	// The returned context will be used for stats handling.
	// For channel stats handling, the context used in HandleChannel for this
	// channel will be derived from the context returned.
	// For RPC stats handling,
	//  - On server side, the context used in HandleRPC for all RPCs on this
	// channel will be derived from the context returned.
	//  - On client side, the context is not derived from the context returned.
	TagChannel(context.Context, ChanTagInfo) context.Context
	// HandleChannel processes the Channel stats.
	HandleChannel(context.Context, ChanStats)
}

// HandlerBuilder builds a Handler.
type HandlerBuilder func(isServer bool) Handler

type handlerChain struct {
	handlers []Handler
}

// TagRPC attaches some information to the given context.
func (h *handlerChain) TagRPC(ctx context.Context, info RPCTagInfo) context.Context {
	for _, handler := range h.handlers {
		ctx = handler.TagRPC(ctx, info)
	}
	return ctx
}

// HandleRPC processes the RPC stats.
func (h *handlerChain) HandleRPC(ctx context.Context, rs RPCStats) {
	for _, handler := range h.handlers {
		handler.HandleRPC(ctx, rs)
	}
}

// TagChannel attaches some information to the given context.
func (h *handlerChain) TagChannel(ctx context.Context, info ChanTagInfo) context.Context {
	for _, handler := range h.handlers {
		ctx = handler.TagChannel(ctx, info)
	}
	return ctx
}

// HandleChannel processes the Channel stats.
func (h *handlerChain) HandleChannel(ctx context.Context, cs ChanStats) {
	for _, handler := range h.handlers {
		handler.HandleChannel(ctx, cs)
	}
}

// GetServerHandler gets the server side stats handler.
func GetServerHandler() Handler {
	g := currentGeneration()
	g.serverOnce.Do(
		func() { g.server = BuildHandlerChainWithBuilders(g.settings, g.builders, true) },
	)
	return g.server
}

// GetClientHandler gets the client side stats handler.
func GetClientHandler() Handler {
	g := currentGeneration()
	g.clientOnce.Do(
		func() { g.client = BuildHandlerChainWithBuilders(g.settings, g.builders, false) },
	)
	return g.client
}

// BuildHandlerChainWithBuilders builds one stats handler chain from explicit settings and builders.
func BuildHandlerChainWithBuilders(
	settings Settings,
	builders map[string]HandlerBuilder,
	isServer bool,
) Handler {
	h := &handlerChain{handlers: make([]Handler, 0)}
	raw := settings.Client
	if isServer {
		raw = settings.Server
	}
	for _, name := range ParseHandlerNames(raw) {
		builder := builders[name]
		if builder == nil {
			slog.Warn("fault to get stats handler builder", slog.String("name", name))
			continue
		}
		if built := builder(isServer); built != nil {
			h.handlers = append(h.handlers, built)
		}
	}
	switch len(h.handlers) {
	case 0:
		return NoOpHandler
	case 1:
		return h.handlers[0]
	default:
		return h
	}
}

// ProviderSettings contains provider-specific stats payloads.
type ProviderSettings struct {
	OTel map[string]any `mapstructure:"otel"`
}

// Settings contains resolved observability stats settings.
type Settings struct {
	Server    string           `mapstructure:"server"`
	Client    string           `mapstructure:"client"`
	Providers ProviderSettings `mapstructure:"providers"`
}

var settingsV Settings

// Configure replaces the stats settings and clears memoized handler chains.
func Configure(next Settings) {
	mu.Lock()
	defer mu.Unlock()
	next.Providers.OTel = configtree.NormalizeMap(next.Providers.OTel)
	settingsV = next
	generation = nil
}

// CurrentSettings returns the current stats settings.
func CurrentSettings() Settings {
	mu.RLock()
	defer mu.RUnlock()
	out := settingsV
	out.Providers.OTel = configtree.NormalizeMap(out.Providers.OTel)
	return out
}

// ParseHandlerNames parses a comma-separated handler list, trimming spaces and
// deduplicating names while preserving order.
func ParseHandlerNames(raw string) []string {
	items := strings.Split(raw, ",")
	names := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		name := strings.TrimSpace(item)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	return names
}
