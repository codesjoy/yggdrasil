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

package settings

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/codesjoy/yggdrasil/v3/capabilities"
	"github.com/codesjoy/yggdrasil/v3/discovery/resolver"
	"github.com/codesjoy/yggdrasil/v3/observability/logger"
	"github.com/codesjoy/yggdrasil/v3/observability/stats"
	grpcprotocol "github.com/codesjoy/yggdrasil/v3/transport/protocol/grpc"
	rpchttp "github.com/codesjoy/yggdrasil/v3/transport/protocol/rpchttp"
	"github.com/codesjoy/yggdrasil/v3/transport/runtime/client"
	"github.com/codesjoy/yggdrasil/v3/transport/runtime/client/balancer"
)

// Compile normalizes the raw framework root into per-module resolved settings.
func Compile(root Root) (Resolved, error) {
	fw := root.Yggdrasil
	resolved := Resolved{
		Root:      root,
		Mode:      fw.Mode,
		Overrides: fw.Overrides,
		Server:    fw.Server,
		Logging:   fw.Observability.Logging,
		Discovery: fw.Discovery,
		Balancers: fw.Balancers,
		Telemetry: fw.Observability.Telemetry,
		Admin:     fw.Admin,
		Extensions: Extensions{
			Interceptors: fw.Extensions.Interceptors,
			Middleware:   fw.Extensions.Middleware,
		},
		Clients: client.Settings{
			Services: map[string]client.ServiceSettings{},
		},
		Transports: ResolvedTransports{
			GRPC: grpcprotocol.Settings{
				Client:         fw.Transports.GRPC.Client,
				ClientServices: map[string]grpcprotocol.ClientConfig{},
				Server:         fw.Transports.GRPC.Server,
			},
			HTTP: rpchttp.Settings{
				Client:         fw.Transports.HTTP.Client,
				ClientServices: map[string]rpchttp.ClientConfig{},
				Server:         fw.Transports.HTTP.Server,
			},
			Rest:             fw.Transports.HTTP.Rest,
			SecurityProfiles: cloneSecurityProfiles(fw.Transports.Security.Profiles),
		},
		ModuleViews: map[string]string{
			"logging":                 "yggdrasil.observability.logging",
			"telemetry":               "yggdrasil.observability",
			"telemetry.stats":         "yggdrasil.observability.telemetry.stats",
			"transport.security":      "yggdrasil.transports.security",
			"transport.marshaler":     "yggdrasil.transports.http.rest.marshaler",
			"server.transports":       "yggdrasil.server.transports",
			"extensions.interceptors": "yggdrasil.extensions.interceptors",
			"server.rest.middleware":  "yggdrasil.extensions.middleware",
			"discovery.registry":      "yggdrasil.discovery.registry",
			"discovery.resolvers":     "yggdrasil.discovery.resolvers",
			"discovery.balancers":     "yggdrasil.balancers",
		},
		CapabilityBindings:         map[string][]string{},
		DeclaredCapabilityBindings: compileDeclaredCapabilityBindings(fw),
	}

	if err := normalizeLogging(&resolved.Logging); err != nil {
		return Resolved{}, err
	}
	ensureCollections(&resolved)

	if items, ok := normalizeExtensionOrderList(fw.Extensions.Interceptors.UnaryServer); ok {
		resolved.Server.Interceptors.Unary = items
		resolved.OrderedExtensions.UnaryServer = append([]string(nil), items...)
	}
	if items, ok := normalizeExtensionOrderList(fw.Extensions.Interceptors.StreamServer); ok {
		resolved.Server.Interceptors.Stream = items
		resolved.OrderedExtensions.StreamServer = append([]string(nil), items...)
	}

	defaultClientSettings := fw.Clients.Defaults.ServiceSettings
	if items, ok := normalizeExtensionOrderList(fw.Extensions.Interceptors.UnaryClient); ok {
		defaultClientSettings.Interceptors.Unary = items
		resolved.Root.Yggdrasil.Clients.Defaults.Interceptors.Unary = items
		resolved.OrderedExtensions.UnaryClient = append([]string(nil), items...)
	}
	if items, ok := normalizeExtensionOrderList(fw.Extensions.Interceptors.StreamClient); ok {
		defaultClientSettings.Interceptors.Stream = items
		resolved.OrderedExtensions.StreamClient = append([]string(nil), items...)
	}

	resolved.Server.RestEnabled = resolved.Transports.Rest != nil
	for serviceName, spec := range fw.Clients.Services {
		resolved.Clients.Services[serviceName] = mergeClientServiceSettings(
			defaultClientSettings,
			spec.ServiceSettings,
		)
		resolved.Transports.GRPC.ClientServices[serviceName] = mergeGRPCClientConfig(
			fw.Transports.GRPC.Client,
			spec.Transports.GRPC.Config,
		)
		resolved.Transports.HTTP.ClientServices[serviceName] = mergeHTTPClientConfig(
			fw.Transports.HTTP.Client,
			spec.Transports.HTTP,
		)
	}
	if resolved.Transports.Rest != nil {
		if items, ok := normalizeExtensionOrderList(fw.Extensions.Middleware.RestAll); ok {
			resolved.Transports.Rest.Middleware.All = items
			resolved.OrderedExtensions.RestAll = append([]string(nil), items...)
		}
		if items, ok := normalizeExtensionOrderList(fw.Extensions.Middleware.RestRPC); ok {
			resolved.Transports.Rest.Middleware.RPC = items
			resolved.OrderedExtensions.RestRPC = append([]string(nil), items...)
		}
		if items, ok := normalizeExtensionOrderList(fw.Extensions.Middleware.RestWeb); ok {
			resolved.Transports.Rest.Middleware.Web = items
			resolved.OrderedExtensions.RestWeb = append([]string(nil), items...)
		}
	}

	if err := validateSecurityProfileReferences(resolved); err != nil {
		return Resolved{}, err
	}

	resolved.CapabilityBindings = CompileCapabilityBindings(resolved)

	return resolved, nil
}

func normalizeLogging(logging *logger.Settings) error {
	if logging.Level == "" {
		logging.Level = "info"
	}
	if _, err := parseLoggingLevel(logging.Level); err != nil {
		return err
	}
	if logging.RemoteLevel == "" {
		logging.RemoteLevel = "error"
	}
	if _, err := parseLoggingLevel(logging.RemoteLevel); err != nil {
		return err
	}
	if logging.Outputs != nil {
		if len(logging.Outputs) == 0 {
			return fmt.Errorf("logging.outputs must not be empty")
		}
		if logging.Handlers != nil || logging.Writers != nil {
			return fmt.Errorf("logging.outputs cannot be combined with handlers or writers")
		}
		logging.Handlers = map[string]logger.HandlerSpec{}
		logging.Writers = map[string]logger.WriterSpec{}
		otelCount := 0
		for i, output := range logging.Outputs {
			if output.Level != "" {
				if _, err := parseLoggingLevel(output.Level); err != nil {
					return err
				}
			}
			name := fmt.Sprintf("output-%d", i)
			switch output.Type {
			case "otel":
				otelCount++
				if output.Provider == "" || otelCount > 1 {
					return fmt.Errorf(
						"logging requires one named provider for at most one otel output",
					)
				}
				if output.Writer.Type != "" || len(output.Writer.Config) != 0 || output.AddTrace {
					return fmt.Errorf(
						"otel output uses native context correlation and cannot configure a writer or add_trace",
					)
				}
			case "json", "text":
				if output.Provider != "" {
					return fmt.Errorf("local logging output cannot select a provider")
				}
				writerType := output.Writer.Type
				if writerType == "" {
					writerType = "console"
				}
				logging.Writers[name] = logger.WriterSpec{
					Type:   writerType,
					Config: output.Writer.Config,
				}
				level := output.Level
				if level == "" {
					level = logging.Level
				}
				logging.Handlers[name] = logger.HandlerSpec{
					Type:   output.Type,
					Writer: name,
					Config: map[string]any{
						"level":      level,
						"add_source": output.AddSource,
						"add_trace":  output.AddTrace,
					},
				}
			default:
				return fmt.Errorf("unknown logging output type %q", output.Type)
			}
		}
		return nil
	}

	if logging.Handlers == nil {
		logging.Handlers = map[string]logger.HandlerSpec{}
	}
	if logging.Writers == nil {
		logging.Writers = map[string]logger.WriterSpec{}
	}
	if logging.Interceptors == nil {
		logging.Interceptors = map[string]map[string]any{}
	}
	defaultHandler := logging.Handlers["default"]
	if defaultHandler.Type == "" {
		defaultHandler.Type = "text"
	}
	if defaultHandler.Writer == "" {
		defaultHandler.Writer = "default"
	}
	logging.Handlers["default"] = defaultHandler
	if _, ok := logging.Writers["default"]; !ok {
		logging.Writers["default"] = logger.WriterSpec{Type: "console"}
	}
	return nil
}

func parseLoggingLevel(value string) (slog.Level, error) {
	var level slog.Level
	err := level.UnmarshalText([]byte(value))
	return level, err
}

func ensureCollections(resolved *Resolved) {
	if resolved.Discovery.Resolvers == nil {
		resolved.Discovery.Resolvers = map[string]resolver.Spec{}
	}
	if resolved.Balancers.Defaults == nil {
		resolved.Balancers.Defaults = map[string]balancer.Spec{}
	}
	if resolved.Balancers.Services == nil {
		resolved.Balancers.Services = map[string]map[string]balancer.Spec{}
	}
	if resolved.Root.Yggdrasil.Clients.Services == nil {
		resolved.Root.Yggdrasil.Clients.Services = map[string]ClientServiceSpec{}
	}
	if resolved.Transports.SecurityProfiles == nil {
		resolved.Transports.SecurityProfiles = map[string]SecurityProfileSpec{}
	}
}

func cloneSecurityProfiles(src map[string]SecurityProfileSpec) map[string]SecurityProfileSpec {
	if src == nil {
		return map[string]SecurityProfileSpec{}
	}
	out := make(map[string]SecurityProfileSpec, len(src))
	for name, spec := range src {
		out[name] = SecurityProfileSpec{
			Type:   spec.Type,
			Config: cloneAnyMap(spec.Config),
		}
	}
	return out
}

func normalizeOrderList(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := dedupStrings(items)
	if len(out) == 0 {
		return nil
	}
	return slices.Clip(out)
}

func normalizeExtensionOrderList(raw any) ([]string, bool) {
	switch value := raw.(type) {
	case nil:
		return nil, false
	case []string:
		return normalizeOrderList(value), true
	case []any:
		items := make([]string, 0, len(value))
		for _, item := range value {
			str, ok := item.(string)
			if !ok {
				return nil, false
			}
			items = append(items, str)
		}
		return normalizeOrderList(items), true
	case string:
		if strings.TrimSpace(value) == "" {
			return nil, false
		}
		return nil, false
	case map[string]any:
		return nil, false
	default:
		return nil, false
	}
}

// CompileCapabilityBindings derives the built-in capability bindings from
// resolved settings.
func CompileCapabilityBindings(resolved Resolved) map[string][]string {
	out := map[string][]string{}
	out[capabilities.LoggerHandlerSpec.Name] = sortedHandlerTypes(resolved.Logging.Handlers)
	out[capabilities.LoggerWriterSpec.Name] = sortedWriterTypes(resolved.Logging.Writers)
	if resolved.Logging.Outputs != nil && len(resolved.Logging.Handlers) == 0 {
		delete(out, capabilities.LoggerHandlerSpec.Name)
		delete(out, capabilities.LoggerWriterSpec.Name)
	}
	if resolved.Telemetry.Tracer != "" {
		out[capabilities.TracerProviderSpec.Name] = []string{resolved.Telemetry.Tracer}
	}
	if resolved.Telemetry.Meter != "" {
		out[capabilities.MeterProviderSpec.Name] = []string{resolved.Telemetry.Meter}
	}
	for _, output := range resolved.Logging.Outputs {
		if output.Type == "otel" {
			out[capabilities.LoggerProviderSpec.Name] = []string{output.Provider}
		}
	}
	statsNames := dedupStrings(append(
		stats.ParseHandlerNames(resolved.Telemetry.Stats.Server),
		stats.ParseHandlerNames(resolved.Telemetry.Stats.Client)...,
	))
	if len(statsNames) > 0 {
		out[capabilities.StatsHandlerSpec.Name] = statsNames
	}
	securityTypes := map[string]struct{}{}
	for _, spec := range resolved.Transports.SecurityProfiles {
		if spec.Type == "" {
			continue
		}
		securityTypes[spec.Type] = struct{}{}
	}
	if len(securityTypes) > 0 {
		out[capabilities.SecurityProfileProviderSpec.Name] = slices.Sorted(maps.Keys(securityTypes))
	}
	if resolved.Transports.Rest != nil {
		schemes := slices.Clone(resolved.Transports.Rest.Marshaler.Support)
		if len(schemes) == 0 {
			schemes = []string{"jsonpb"}
		}
		out[capabilities.MarshalerSchemeSpec.Name] = dedupStrings(schemes)
	}

	serverProtocols := dedupStrings(append([]string(nil), resolved.Server.Transports...))
	if len(serverProtocols) > 0 {
		out[capabilities.TransportServerProviderSpec.Name] = serverProtocols
	}

	clientProtocols := []string{grpcprotocol.Protocol, rpchttp.Protocol}
	for _, cfg := range resolved.Clients.Services {
		for _, endpoint := range cfg.Remote.Endpoints {
			if endpoint.Protocol != "" {
				clientProtocols = append(clientProtocols, endpoint.Protocol)
			}
		}
	}
	out[capabilities.TransportClientProviderSpec.Name] = dedupStrings(clientProtocols)

	out[capabilities.UnaryServerInterceptorSpec.Name] = dedupStrings(
		append([]string(nil), resolved.Server.Interceptors.Unary...),
	)
	out[capabilities.StreamServerInterceptorSpec.Name] = dedupStrings(
		append([]string(nil), resolved.Server.Interceptors.Stream...),
	)
	clientUnary := append(
		[]string(nil),
		resolved.Root.Yggdrasil.Clients.Defaults.Interceptors.Unary...)
	clientStream := append(
		[]string(nil),
		resolved.Root.Yggdrasil.Clients.Defaults.Interceptors.Stream...)
	for _, cfg := range resolved.Clients.Services {
		clientUnary = append(clientUnary, cfg.Interceptors.Unary...)
		clientStream = append(clientStream, cfg.Interceptors.Stream...)
	}
	out[capabilities.UnaryClientInterceptorSpec.Name] = dedupStrings(clientUnary)
	out[capabilities.StreamClientInterceptorSpec.Name] = dedupStrings(clientStream)

	restMiddlewares := []string{"marshaler"}
	if resolved.Transports.Rest != nil {
		restMiddlewares = append(restMiddlewares, resolved.Transports.Rest.Middleware.All...)
		restMiddlewares = append(restMiddlewares, resolved.Transports.Rest.Middleware.RPC...)
		restMiddlewares = append(restMiddlewares, resolved.Transports.Rest.Middleware.Web...)
	}
	out[capabilities.RESTMiddlewareSpec.Name] = dedupStrings(restMiddlewares)

	if resolved.Discovery.Registry.Type != "" {
		out[capabilities.RegistryProviderSpec.Name] = []string{resolved.Discovery.Registry.Type}
	}
	resolverTypes := make([]string, 0, len(resolved.Discovery.Resolvers))
	for _, spec := range resolved.Discovery.Resolvers {
		if spec.Type == "" {
			continue
		}
		resolverTypes = append(resolverTypes, spec.Type)
	}
	out[capabilities.ResolverProviderSpec.Name] = dedupStrings(resolverTypes)

	balancerTypes := []string{balancer.DefaultBalancerType}
	for _, spec := range resolved.Balancers.Defaults {
		if spec.Type != "" {
			balancerTypes = append(balancerTypes, spec.Type)
		}
	}
	for _, items := range resolved.Balancers.Services {
		for _, spec := range items {
			if spec.Type != "" {
				balancerTypes = append(balancerTypes, spec.Type)
			}
		}
	}
	out[capabilities.BalancerProviderSpec.Name] = dedupStrings(balancerTypes)
	return out
}

func compileDeclaredCapabilityBindings(fw Framework) map[string][]string {
	out := map[string][]string{}
	add := func(capability string, values ...string) {
		for _, value := range values {
			value = strings.TrimSpace(value)
			if value == "" {
				continue
			}
			out[capability] = append(out[capability], value)
		}
	}

	for _, output := range fw.Observability.Logging.Outputs {
		if output.Type == "otel" {
			add(capabilities.LoggerProviderSpec.Name, output.Provider)
		} else {
			add(capabilities.LoggerHandlerSpec.Name, output.Type)
			writerType := output.Writer.Type
			if writerType == "" {
				writerType = "console"
			}
			add(capabilities.LoggerWriterSpec.Name, writerType)
		}
	}
	for _, spec := range fw.Observability.Logging.Handlers {
		add(capabilities.LoggerHandlerSpec.Name, normalizedHandlerType(spec.Type))
	}
	for _, spec := range fw.Observability.Logging.Writers {
		add(capabilities.LoggerWriterSpec.Name, spec.Type)
	}
	add(capabilities.TracerProviderSpec.Name, fw.Observability.Telemetry.Tracer)
	add(capabilities.MeterProviderSpec.Name, fw.Observability.Telemetry.Meter)
	add(
		capabilities.StatsHandlerSpec.Name,
		stats.ParseHandlerNames(fw.Observability.Telemetry.Stats.Server)...,
	)
	add(
		capabilities.StatsHandlerSpec.Name,
		stats.ParseHandlerNames(fw.Observability.Telemetry.Stats.Client)...,
	)
	for _, spec := range fw.Transports.Security.Profiles {
		add(capabilities.SecurityProfileProviderSpec.Name, spec.Type)
	}
	if fw.Transports.HTTP.Rest != nil {
		add(capabilities.MarshalerSchemeSpec.Name, fw.Transports.HTTP.Rest.Marshaler.Support...)
		add(
			capabilities.RESTMiddlewareSpec.Name,
			fw.Transports.HTTP.Rest.Middleware.All...,
		)
		add(
			capabilities.RESTMiddlewareSpec.Name,
			fw.Transports.HTTP.Rest.Middleware.RPC...,
		)
		add(
			capabilities.RESTMiddlewareSpec.Name,
			fw.Transports.HTTP.Rest.Middleware.Web...,
		)
	}
	add(capabilities.TransportServerProviderSpec.Name, fw.Server.Transports...)
	addClientEndpointProtocols(fw.Clients, add)
	add(capabilities.UnaryServerInterceptorSpec.Name, fw.Server.Interceptors.Unary...)
	add(capabilities.StreamServerInterceptorSpec.Name, fw.Server.Interceptors.Stream...)
	addClientInterceptorValues(fw.Clients, add)
	add(capabilities.RegistryProviderSpec.Name, fw.Discovery.Registry.Type)
	for _, spec := range fw.Discovery.Resolvers {
		add(capabilities.ResolverProviderSpec.Name, spec.Type)
	}
	for _, spec := range fw.Balancers.Defaults {
		add(capabilities.BalancerProviderSpec.Name, spec.Type)
	}
	for _, specs := range fw.Balancers.Services {
		for _, spec := range specs {
			add(capabilities.BalancerProviderSpec.Name, spec.Type)
		}
	}

	for capability, values := range out {
		slices.Sort(values)
		out[capability] = dedupStrings(values)
	}
	return out
}

func addClientEndpointProtocols(
	clients Clients,
	add func(string, ...string),
) {
	for _, endpoint := range clients.Defaults.Remote.Endpoints {
		add(capabilities.TransportClientProviderSpec.Name, endpoint.Protocol)
	}
	addEndpoints := func(endpoints *[]resolver.BaseEndpoint) {
		if endpoints == nil {
			return
		}
		for _, endpoint := range *endpoints {
			add(capabilities.TransportClientProviderSpec.Name, endpoint.Protocol)
		}
	}
	for _, service := range clients.Services {
		if service.ServiceSettings.Remote != nil {
			addEndpoints(service.ServiceSettings.Remote.Endpoints)
		}
	}
}

func addClientInterceptorValues(
	clients Clients,
	add func(string, ...string),
) {
	add(capabilities.UnaryClientInterceptorSpec.Name, clients.Defaults.Interceptors.Unary...)
	add(capabilities.StreamClientInterceptorSpec.Name, clients.Defaults.Interceptors.Stream...)
	addInterceptors := func(interceptors *interceptorConfigOverlay) {
		if interceptors == nil {
			return
		}
		if interceptors.Unary != nil {
			add(capabilities.UnaryClientInterceptorSpec.Name, (*interceptors.Unary)...)
		}
		if interceptors.Stream != nil {
			add(capabilities.StreamClientInterceptorSpec.Name, (*interceptors.Stream)...)
		}
	}
	for _, service := range clients.Services {
		addInterceptors(service.ServiceSettings.Interceptors)
	}
}

type securityProfileReferenceError struct {
	target  string
	profile string
}

func (e *securityProfileReferenceError) Error() string {
	return fmt.Sprintf("%s references undefined security profile %q", e.target, e.profile)
}

// DiagnosticContext identifies the invalid configuration reference.
func (e *securityProfileReferenceError) DiagnosticContext() map[string]string {
	return map[string]string{
		"target":  e.target,
		"profile": e.profile,
		"reason":  "undefined security profile",
		"fix":     "define the referenced profile under yggdrasil.transports.security.profiles",
	}
}

func validateSecurityProfileReferences(resolved Resolved) error {
	defined := resolved.Transports.SecurityProfiles
	check := func(name, key string) error {
		if strings.TrimSpace(name) == "" {
			return nil
		}
		if _, ok := defined[name]; ok {
			return nil
		}
		return &securityProfileReferenceError{target: key, profile: name}
	}
	if err := check(
		resolved.Transports.GRPC.Server.SecurityProfile,
		"yggdrasil.transports.grpc.server.security_profile",
	); err != nil {
		return err
	}
	if err := check(
		resolved.Transports.GRPC.Client.Transport.SecurityProfile,
		"yggdrasil.transports.grpc.client.transport.security_profile",
	); err != nil {
		return err
	}
	for serviceName, cfg := range resolved.Transports.GRPC.ClientServices {
		if err := check(
			cfg.Transport.SecurityProfile,
			"yggdrasil.clients.services."+serviceName+".transports.grpc.transport.security_profile",
		); err != nil {
			return err
		}
	}
	if err := check(
		resolved.Transports.HTTP.Server.SecurityProfile,
		"yggdrasil.transports.http.server.security_profile",
	); err != nil {
		return err
	}
	if err := check(
		resolved.Transports.HTTP.Client.SecurityProfile,
		"yggdrasil.transports.http.client.security_profile",
	); err != nil {
		return err
	}
	if cfg := resolved.Transports.Rest; cfg != nil {
		if err := check(
			cfg.SecurityProfile,
			"yggdrasil.transports.http.rest.security_profile",
		); err != nil {
			return err
		}
	}
	for serviceName, cfg := range resolved.Transports.HTTP.ClientServices {
		if err := check(
			cfg.SecurityProfile,
			"yggdrasil.clients.services."+serviceName+".transports.http.security_profile",
		); err != nil {
			return err
		}
	}
	return nil
}

func sortedHandlerTypes(in map[string]logger.HandlerSpec) []string {
	keys := make([]string, 0, len(in))
	for _, spec := range in {
		if spec.Type == "" {
			continue
		}
		keys = append(keys, normalizedHandlerType(spec.Type))
	}
	if len(keys) == 0 {
		keys = append(keys, "text")
	}
	slices.Sort(keys)
	return dedupStrings(keys)
}

func normalizedHandlerType(typeName string) string {
	if typeName == "console" {
		return "text"
	}
	return typeName
}

func sortedWriterTypes(in map[string]logger.WriterSpec) []string {
	keys := make([]string, 0, len(in))
	for _, spec := range in {
		if spec.Type == "" {
			continue
		}
		keys = append(keys, spec.Type)
	}
	if len(keys) == 0 {
		keys = append(keys, "console")
	}
	slices.Sort(keys)
	return dedupStrings(keys)
}
