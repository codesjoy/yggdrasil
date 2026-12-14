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
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/codesjoy/yggdrasil/v3/observability/stats"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

func BenchmarkOTelRPC(b *testing.B) {
	h := newCliHandlerWithRuntime(
		&Config{EnableMetrics: true, ReceivedEvent: true, SentEvent: true},
		HandlerRuntime{
			TracerProvider: tracenoop.NewTracerProvider(),
			MeterProvider:  noop.NewMeterProvider(),
			Propagator:     propagation.TraceContext{},
		},
	)
	tag := &stats.RPCTagInfoBase{FullMethod: "/svc/Call"}
	now := time.Now()
	out := &stats.RPCOutPayloadBase{Client: true, TransportSize: 32}
	in := &stats.RPCInPayloadBase{Client: true, TransportSize: 32}
	end := &stats.RPCEndBase{Client: true, BeginTime: now, EndTime: now.Add(time.Millisecond)}
	h.TagRPC(context.Background(), tag)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		ctx := h.TagRPC(context.Background(), tag)
		h.HandleRPC(ctx, out)
		h.HandleRPC(ctx, in)
		h.HandleRPC(ctx, end)
	}
}

func BenchmarkOTelHandlerInit(b *testing.B) {
	cfg := &Config{EnableMetrics: true, ReceivedEvent: true, SentEvent: true}
	runtime := HandlerRuntime{
		TracerProvider: tracenoop.NewTracerProvider(),
		MeterProvider:  noop.NewMeterProvider(),
		Propagator:     propagation.TraceContext{},
	}
	b.ReportAllocs()
	for range b.N {
		h := newCliHandlerWithRuntime(cfg, runtime)
		h.TagRPC(context.Background(), &stats.RPCTagInfoBase{FullMethod: "/svc/Call"})
	}
}

func BenchmarkOTelRPCUncached(b *testing.B) {
	h := newCliHandlerWithRuntime(
		&Config{EnableMetrics: true, ReceivedEvent: true, SentEvent: true},
		HandlerRuntime{
			TracerProvider: tracenoop.NewTracerProvider(),
			MeterProvider:  noop.NewMeterProvider(),
			Propagator:     propagation.TraceContext{},
		},
	)
	// Fill the bounded cache before measuring the normal overflow path.
	for i := range methodCacheLimit {
		h.TagRPC(context.Background(), &stats.RPCTagInfoBase{
			FullMethod: fmt.Sprintf("/svc/Warm%d", i),
		})
	}
	benchmarkOTelRPCEvents(b, h, "/overflow/Call")
}

func BenchmarkOTelRPCSDK(b *testing.B) {
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()))
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader()))
	b.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	b.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	h := newCliHandlerWithRuntime(
		&Config{EnableMetrics: true, ReceivedEvent: true, SentEvent: true},
		HandlerRuntime{
			TracerProvider: tp,
			MeterProvider:  mp,
			Propagator:     propagation.TraceContext{},
		},
	)
	h.TagRPC(context.Background(), &stats.RPCTagInfoBase{FullMethod: "/svc/Call"})
	benchmarkOTelRPCEvents(b, h, "/svc/Call")
}

func benchmarkOTelRPCEvents(b *testing.B, h stats.Handler, method string) {
	b.Helper()
	tag := &stats.RPCTagInfoBase{FullMethod: method}
	now := time.Now()
	out := &stats.RPCOutPayloadBase{Client: true, TransportSize: 32}
	in := &stats.RPCInPayloadBase{Client: true, TransportSize: 32}
	end := &stats.RPCEndBase{Client: true, BeginTime: now, EndTime: now.Add(time.Millisecond)}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		ctx := h.TagRPC(context.Background(), tag)
		h.HandleRPC(ctx, out)
		h.HandleRPC(ctx, in)
		h.HandleRPC(ctx, end)
	}
}
