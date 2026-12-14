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

package app

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	ggrpc "google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/codesjoy/yggdrasil/v3/config"
	"github.com/codesjoy/yggdrasil/v3/config/source/memory"
	"github.com/codesjoy/yggdrasil/v3/rpc/interceptor"
	yserver "github.com/codesjoy/yggdrasil/v3/transport/runtime/server"
)

type (
	telemetryEchoService interface{ echo() }
	telemetryEcho        struct{}
)

func (telemetryEcho) echo() {}

func TestTwoAppsRecordTransportSpansAndKeepProvidersAfterLoggingReload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	type fixture struct {
		app       *App
		manager   *config.Manager
		recorder  *tracetest.SpanRecorder
		addresses map[string]string
		reader    *sdkmetric.ManualReader
	}
	apps := make([]fixture, 0, 2)
	for _, name := range []string{"telemetry-a", "telemetry-b"} {
		recorder := tracetest.NewSpanRecorder()
		provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
		reader := sdkmetric.NewManualReader()
		meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		cfg := minimalV3Config("grpc")
		fw := cfg["yggdrasil"].(map[string]any)
		fw["server"].(map[string]any)["transports"] = []any{"grpc", "http"}
		for _, protocol := range []string{"grpc", "http"} {
			fw["transports"].(map[string]any)[protocol].(map[string]any)["server"].(map[string]any)["address"] = "127.0.0.1:0"
		}
		fw["observability"] = map[string]any{"telemetry": map[string]any{
			"tracer": "test-tracer",
			"meter":  "test-meter",
			"stats":  map[string]any{"server": "otel"},
		}}
		a, manager := newTestAppWithConfig(
			t,
			name,
			cfg,
			WithCapabilityRegistrations(otelRegistration(provider, meter)),
		)
		require.NoError(t, a.Prepare(ctx))
		// Registration here keeps this fixture free of Compose-driven restart rules.
		a.opts.server.RegisterService(&yserver.ServiceDesc{
			ServiceName: "test.Echo",
			HandlerType: (*telemetryEchoService)(nil),
			Methods: []yserver.MethodDesc{
				{
					MethodName: "Call",
					Handler: func(_ any, _ context.Context, decode func(any) error, _ interceptor.UnaryServerInterceptor) (any, error) {
						request := new(wrapperspb.StringValue)
						if err := decode(request); err != nil {
							return nil, err
						}
						return request, nil
					},
				},
			},
		}, telemetryEcho{})
		require.NoError(t, a.Start(ctx))
		t.Cleanup(
			func() { require.NoError(t, a.Stop(context.Background())); require.NoError(t, manager.Close()) },
		)
		addresses := make(map[string]string)
		for _, endpoint := range a.opts.server.Endpoints() {
			addresses[endpoint.Protocol()] = endpoint.Address()
		}
		apps = append(
			apps,
			fixture{
				app:       a,
				manager:   manager,
				recorder:  recorder,
				addresses: addresses,
				reader:    reader,
			},
		)
	}
	call := func(f fixture) {
		conn, err := ggrpc.NewClient(
			f.addresses["grpc"],
			ggrpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		require.NoError(t, err)
		defer conn.Close() //nolint:errcheck
		reply := new(wrapperspb.StringValue)
		require.NoError(t, conn.Invoke(ctx, "/test.Echo/Call", wrapperspb.String("grpc"), reply))
		require.Equal(t, "grpc", reply.Value)
		request, err := http.NewRequestWithContext(
			ctx,
			http.MethodPost,
			"http://"+f.addresses["http"]+"/test.Echo/Call",
			bytes.NewBufferString(`"http"`),
		)
		require.NoError(t, err)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		require.NoError(t, err)
		body, err := io.ReadAll(response.Body)
		require.NoError(t, response.Body.Close())
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, response.StatusCode, string(body))
	}
	call(apps[0])
	require.Eventually(
		t,
		func() bool { return len(apps[0].recorder.Ended()) == 2 },
		time.Second,
		time.Millisecond,
	)
	require.Empty(t, apps[1].recorder.Ended())
	require.Equal(t, uint64(2), durationCount(t, apps[0].reader))
	require.Zero(t, durationCount(t, apps[1].reader))
	call(apps[1])
	require.Eventually(
		t,
		func() bool { return len(apps[1].recorder.Ended()) == 2 },
		time.Second,
		time.Millisecond,
	)
	for _, f := range apps {
		before := f.app.currentRuntimeSnapshot()
		require.NoError(
			t,
			f.manager.LoadLayer(
				"logging",
				config.PriorityOverride,
				memory.NewSource("logging", map[string]any{
					"yggdrasil": map[string]any{
						"observability": map[string]any{
							"logging": map[string]any{"remote_level": "warn"},
						},
					},
				}),
			),
		)
		require.NoError(t, f.app.Reload(ctx))
		require.Same(t, before.TracerProvider, f.app.currentRuntimeSnapshot().TracerProvider)
		require.Same(t, before.ServerStats, f.app.currentRuntimeSnapshot().ServerStats)
		call(f)
		require.Eventually(
			t,
			func() bool { return len(f.recorder.Ended()) == 4 },
			time.Second,
			time.Millisecond,
		)
	}
	require.Len(t, apps[0].recorder.Ended(), 4)
	require.Len(t, apps[1].recorder.Ended(), 4)
	require.Equal(t, uint64(4), durationCount(t, apps[0].reader))
	require.Equal(t, uint64(4), durationCount(t, apps[1].reader))
}

func durationCount(t *testing.T, reader *sdkmetric.ManualReader) uint64 {
	t.Helper()
	var data metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &data))
	var count uint64
	for _, scope := range data.ScopeMetrics {
		for _, metric := range scope.Metrics {
			if metric.Name != "rpc.server.duration" {
				continue
			}
			histogram, ok := metric.Data.(metricdata.Histogram[float64])
			require.True(t, ok)
			for _, point := range histogram.DataPoints {
				count += point.Count
			}
		}
	}
	return count
}
