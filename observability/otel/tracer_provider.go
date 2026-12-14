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

package otel

import (
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// DefaultPropagator returns the framework default trace propagator.
func DefaultPropagator() propagation.TextMapPropagator {
	return propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	)
}

// ConfigureDefaultPropagator installs the default trace propagator.
func ConfigureDefaultPropagator() {
	otel.SetTextMapPropagator(DefaultPropagator())
}

// TracerProviderBuilder is a function that returns a TracerProvider.
type TracerProviderBuilder func(name string) trace.TracerProvider

var tracerBuildersMu sync.RWMutex

var tracerBuilders = make(map[string]TracerProviderBuilder)

// RegisterTracerProviderBuilder registers a TracerProviderBuilder.
func RegisterTracerProviderBuilder(name string, constructor TracerProviderBuilder) {
	tracerBuildersMu.Lock()
	defer tracerBuildersMu.Unlock()
	tracerBuilders[name] = constructor
}

// ConfigureTracerProviderBuilders replaces all tracer provider builders in one shot.
func ConfigureTracerProviderBuilders(builders map[string]TracerProviderBuilder) {
	tracerBuildersMu.Lock()
	defer tracerBuildersMu.Unlock()
	tracerBuilders = make(map[string]TracerProviderBuilder, len(builders))
	for name, constructor := range builders {
		tracerBuilders[name] = constructor
	}
}

// GetTracerProviderBuilder returns a TracerProviderBuilder.
func GetTracerProviderBuilder(name string) (TracerProviderBuilder, bool) {
	tracerBuildersMu.RLock()
	defer tracerBuildersMu.RUnlock()
	constructor, ok := tracerBuilders[name]
	return constructor, ok
}
