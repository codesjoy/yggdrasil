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

import "github.com/codesjoy/yggdrasil/v3/internal/settings"

type defaultDeclaration struct {
	capability string
	paths      []string
	preferred  []string
	value      func(settings.Resolved) string
}

// Declaration order preserves selection and diagnostic precedence.
var defaultDeclarations = []defaultDeclaration{
	{
		capLoggerHandler,
		[]string{"yggdrasil.observability.logging.handlers.default.type"},
		[]string{"text", "json"},
		func(r settings.Resolved) string {
			return normalizedHandlerType(r.Logging.Handlers["default"].Type)
		},
	},
	{
		capLoggerWriter,
		[]string{"yggdrasil.observability.logging.writers.default.type"},
		[]string{"console", "file"},
		func(r settings.Resolved) string {
			return r.Logging.Writers["default"].Type
		},
	},
	{
		capTracer,
		[]string{"yggdrasil.observability.telemetry.tracer"},
		[]string{"otel"},
		func(r settings.Resolved) string { return r.Telemetry.Tracer },
	},
	{
		capMeter,
		[]string{"yggdrasil.observability.telemetry.meter"},
		[]string{"otel"},
		func(r settings.Resolved) string { return r.Telemetry.Meter },
	},
	{
		capRegistry,
		[]string{"yggdrasil.discovery.registry.type"},
		[]string{"multi_registry"},
		func(r settings.Resolved) string { return r.Discovery.Registry.Type },
	},
}

type chainDeclaration struct {
	path       string
	capability string
	paths      []string
	items      func(settings.Resolved) ([]string, bool)
}

var chainDeclarations = []chainDeclaration{
	{chainUnaryServer, capUnaryServer, []string{
		"yggdrasil.server.interceptors.unary", "yggdrasil.extensions.interceptors.unary_server",
	}, func(r settings.Resolved) ([]string, bool) { return r.Server.Interceptors.Unary, true }},
	{chainStreamServer, capStreamServer, []string{
		"yggdrasil.server.interceptors.stream", "yggdrasil.extensions.interceptors.stream_server",
	}, func(r settings.Resolved) ([]string, bool) { return r.Server.Interceptors.Stream, true }},
	{
		chainUnaryClient,
		capUnaryClient,
		[]string{
			"yggdrasil.clients.defaults.interceptors.unary",
			"yggdrasil.extensions.interceptors.unary_client",
		},
		func(r settings.Resolved) ([]string, bool) {
			return r.Root.Yggdrasil.Clients.Defaults.Interceptors.Unary, true
		},
	},
	{
		chainStreamClient,
		capStreamClient,
		[]string{
			"yggdrasil.clients.defaults.interceptors.stream",
			"yggdrasil.extensions.interceptors.stream_client",
		},
		func(r settings.Resolved) ([]string, bool) {
			return r.Root.Yggdrasil.Clients.Defaults.Interceptors.Stream, true
		},
	},
	{chainRESTAll, capRESTMW, []string{
		"yggdrasil.transports.http.rest.middleware.all", "yggdrasil.extensions.middleware.rest_all",
	}, func(r settings.Resolved) ([]string, bool) {
		if r.Transports.Rest == nil {
			return nil, false
		}
		return r.Transports.Rest.Middleware.All, true
	}},
	{chainRESTRPC, capRESTMW, []string{
		"yggdrasil.transports.http.rest.middleware.rpc", "yggdrasil.extensions.middleware.rest_rpc",
	}, func(r settings.Resolved) ([]string, bool) {
		if r.Transports.Rest == nil {
			return nil, false
		}
		return r.Transports.Rest.Middleware.RPC, true
	}},
	{chainRESTWeb, capRESTMW, []string{
		"yggdrasil.transports.http.rest.middleware.web", "yggdrasil.extensions.middleware.rest_web",
	}, func(r settings.Resolved) ([]string, bool) {
		if r.Transports.Rest == nil {
			return nil, false
		}
		return r.Transports.Rest.Middleware.Web, true
	}},
}
