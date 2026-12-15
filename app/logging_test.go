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
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"

	yassembly "github.com/codesjoy/yggdrasil/v3/assembly"
	"go.opentelemetry.io/contrib/bridges/otelslog"

	"github.com/codesjoy/yggdrasil/v3/capabilities"
	"github.com/codesjoy/yggdrasil/v3/config"
	"github.com/codesjoy/yggdrasil/v3/config/source/memory"
	"github.com/codesjoy/yggdrasil/v3/internal/settings"
	"github.com/codesjoy/yggdrasil/v3/module"
	"github.com/codesjoy/yggdrasil/v3/observability/logger"
	xotel "github.com/codesjoy/yggdrasil/v3/observability/otel"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/trace"
)

type logCapture struct {
	mu        sync.Mutex
	records   []sdklog.Record
	shutdowns atomic.Int32
}

func (c *logCapture) Export(_ context.Context, records []sdklog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, record := range records {
		c.records = append(c.records, record.Clone())
	}
	return nil
}
func (c *logCapture) ForceFlush(context.Context) error { return nil }
func (c *logCapture) Shutdown(context.Context) error   { c.shutdowns.Add(1); return nil }

type nativeLogModule struct {
	capture *logCapture
	builds  atomic.Int32
	batch   bool
	fail    bool
}

func (*nativeLogModule) Name() string { return "test.native.logs" }
func (m *nativeLogModule) Capabilities() []module.Capability {
	return []module.Capability{
		capabilities.ProvideNamed(
			capabilities.LoggerProviderSpec,
			"test-logs",
			xotel.LoggerProviderBuilder(
				func(context.Context, string) (otellog.LoggerProvider, error) {
					m.builds.Add(1)
					if m.fail {
						return nil, errors.New("log provider failed")
					}
					var processor sdklog.Processor = sdklog.NewSimpleProcessor(m.capture)
					if m.batch {
						processor = sdklog.NewBatchProcessor(m.capture)
					}
					return sdklog.NewLoggerProvider(sdklog.WithProcessor(processor)), nil
				},
			),
		),
	}
}

func nativeLogConfig(level string, local bool) map[string]any {
	outputs := []any{map[string]any{"type": "otel", "provider": "test-logs"}}
	if local {
		outputs = append(outputs, map[string]any{"type": "json", "level": "error"})
	}
	return map[string]any{
		"yggdrasil": map[string]any{
			"observability": map[string]any{
				"logging": map[string]any{"level": level, "outputs": outputs},
			},
		},
	}
}

func TestNativeLogsContextAndIsolation(t *testing.T) {
	ctx := context.Background()
	for _, local := range []bool{false, true} {
		capture := &logCapture{}
		mod := &nativeLogModule{capture: capture}
		a, _ := newInitializedAppWithConfig(
			t,
			"native-logs",
			nativeLogConfig("info", local),
			WithModules(mod),
		)
		snapshot := a.currentRuntimeSnapshot()
		var provider otellog.LoggerProvider
		require.NoError(t, (&runtimeSurface{app: a}).Lookup(&provider))
		require.Same(t, snapshot.LoggerProvider, provider)
		span := trace.NewSpanContext(
			trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}},
		)
		derived := snapshot.Logger.With("component", "worker").WithGroup("request")
		derived.InfoContext(
			trace.ContextWithSpanContext(ctx, span),
			"hello",
			slog.Int("attempt", 3),
		)
		capture.mu.Lock()
		require.Len(t, capture.records, 1)
		record := capture.records[0]
		capture.mu.Unlock()
		require.Equal(t, span.TraceID(), record.TraceID())
		require.Equal(t, span.SpanID(), record.SpanID())
		require.False(t, record.TraceFlags().IsSampled())
		require.Equal(t, "hello", record.Body().AsString())
		attrs := map[string]attribute.Value{}
		record.WalkAttributes(
			func(kv attribute.KeyValue) bool { attrs[string(kv.Key)] = kv.Value; return true },
		)
		require.Equal(t, "worker", attrs["component"].AsString())
		require.Equal(t, "attempt", string(attrs["request"].AsMap()[0].Key))
		require.NoError(t, a.Stop(ctx))
		require.NoError(t, a.Stop(ctx))
		require.Equal(t, int32(1), capture.shutdowns.Load())
	}
}

func TestLoggingReloadRetainsDerivedLoggerAndProvider(t *testing.T) {
	capture := &logCapture{}
	mod := &nativeLogModule{capture: capture}
	a, manager := newInitializedAppWithConfig(
		t,
		"reload-native",
		nativeLogConfig("info", false),
		WithModules(mod),
	)
	defer func() { require.NoError(t, a.Stop(context.Background())) }()
	a.mu.Lock()
	a.state = lifecycleStateRunning
	a.explicitBundleInstalled = true
	a.mu.Unlock()
	before := a.currentRuntimeSnapshot()
	derived := before.Logger.WithGroup("existing").With("field", "value")
	require.False(t, derived.Enabled(context.Background(), slog.LevelDebug))
	require.NoError(
		t,
		manager.LoadLayer(
			"level",
			config.PriorityOverride,
			memory.NewSource("level", nativeLogConfig("debug", false)),
		),
	)
	require.NoError(t, a.Reload(context.Background()))
	require.Same(t, before.Logger, a.currentRuntimeSnapshot().Logger)
	require.Same(t, before.LoggerProvider, a.currentRuntimeSnapshot().LoggerProvider)
	require.True(t, derived.Enabled(context.Background(), slog.LevelDebug))
	require.Equal(t, int32(1), mod.builds.Load())
	derived.Debug("retained")
	require.Len(t, capture.records, 1)
}

func TestLogLevelsPrepareCommitRollback(t *testing.T) {
	cfg := nativeLogConfig("info", false)
	capture := &logCapture{}
	mod := &nativeLogModule{capture: capture}
	a, _ := newInitializedAppWithConfig(t, "level-transaction", cfg, WithModules(mod))
	defer func() { require.NoError(t, a.Stop(context.Background())) }()
	current := a.currentRuntimeSnapshot()
	next := current.Copy()
	next.Resolved.Logging.Level = "debug"
	next.Resolved.Logging.RemoteLevel = "debug"
	prepared, err := a.prepareRuntimeAdapters(next)
	require.NoError(t, err)
	require.False(t, current.Logger.Enabled(context.Background(), slog.LevelDebug))
	require.NoError(t, a.activateRuntimeAdapters(prepared))
	require.True(t, current.Logger.Enabled(context.Background(), slog.LevelDebug))
	require.True(t, current.RemoteLogger.Enabled(context.Background(), slog.LevelDebug))
	require.NoError(t, a.rollbackRuntimeAdapters(prepared))
	require.False(t, current.Logger.Enabled(context.Background(), slog.LevelDebug))
	require.False(t, current.RemoteLogger.Enabled(context.Background(), slog.LevelDebug))
}

func TestNativeLogsBatchDrainAndProcessDiagnostics(t *testing.T) {
	capture := &logCapture{}
	mod := &nativeLogModule{capture: capture, batch: true}
	oldProvider := otel.GetLoggerProvider()
	a, _ := newInitializedAppWithConfig(
		t,
		"batch-logs",
		nativeLogConfig("info", false),
		WithModules(mod),
		WithProcessDefaults(true),
	)
	require.Same(t, a.currentRuntimeSnapshot().LoggerProvider, otel.GetLoggerProvider())
	a.runtimeLogger().Info("queued")
	otel.Handle(errors.New("diagnostic must bypass native logs"))
	require.NoError(t, a.Stop(context.Background()))
	require.Same(t, oldProvider, otel.GetLoggerProvider())
	for _, record := range capture.records {
		require.NotContains(t, record.Body().AsString(), "diagnostic must bypass")
	}
	require.NotEmpty(t, capture.records)
	require.Equal(t, "queued", capture.records[0].Body().AsString())
}

func TestNativeLogProviderFailureAndUnknown(t *testing.T) {
	for _, fail := range []bool{false, true} {
		a, _ := newTestAppWithConfig(t, "bad-native", nativeLogConfig("info", false))
		if fail {
			a, _ = newTestAppWithConfig(
				t,
				"bad-native",
				nativeLogConfig("info", false),
				WithModules(&nativeLogModule{fail: true}),
			)
		}
		err := a.Prepare(context.Background())
		require.Error(t, err)
		require.NoError(t, a.Stop(context.Background()))
	}
}

func benchmarkLoggingSnapshot(b *testing.B, count int) *slog.Logger {
	b.Helper()
	outputs := make([]logger.OutputSpec, count)
	handlers := map[string]logger.HandlerSpec{}
	builders := map[string]logger.HandlerBuilder{
		"json": func(_ string, cfg map[string]any) (slog.Handler, error) {
			return logger.NewJSONHandler(
				&logger.JSONHandlerConfig{
					Writer:  io.Discard,
					Leveler: cfg["runtime_level"].(slog.Leveler),
				},
			)
		},
	}
	for i := range outputs {
		outputs[i].Type = "json"
		handlers[fmt.Sprintf("output-%d", i)] = logger.HandlerSpec{Type: "json"}
	}
	s := &Snapshot{
		Resolved: settings.Resolved{
			Logging: logger.Settings{Level: "info", Outputs: outputs, Handlers: handlers},
		},
		LoggerHandlerBuilders: builders,
	}
	h, err := s.BuildDefaultLoggerHandler()
	require.NoError(b, err)
	return slog.New(h)
}

func BenchmarkLoggingLocal(b *testing.B) {
	for _, count := range []int{1, 2} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			l := benchmarkLoggingSnapshot(b, count)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				l.LogAttrs(
					context.Background(),
					slog.LevelInfo,
					"bench",
					slog.Int("id", i),
					slog.String("name", "worker"),
					slog.Bool("enabled", true),
				)
			}
		})
	}
	b.Run("filtered", func(b *testing.B) {
		l := benchmarkLoggingSnapshot(b, 1)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			l.Debug("filtered")
		}
	})
}

type localLogWriter struct {
	bytes.Buffer
	closes atomic.Int32
}

func (w *localLogWriter) Close() error { w.closes.Add(1); return nil }

type localLogModule struct {
	writers  map[string]*localLogWriter
	builds   atomic.Int32
	failName string
}

func (*localLogModule) Name() string { return "test.local.logs" }
func (m *localLogModule) Capabilities() []module.Capability {
	return []module.Capability{
		capabilities.ProvideNamed(
			capabilities.LoggerWriterSpec,
			"capture",
			logger.WriterBuilder(func(name string) (io.Writer, error) {
				m.builds.Add(1)
				if name == m.failName {
					return nil, errors.New("writer failed")
				}
				writer := &localLogWriter{}
				m.writers[name] = writer
				return writer, nil
			}),
		),
	}
}

func TestLocalOutputsLevelsReuseAndIsolation(t *testing.T) {
	ctx := context.Background()
	makeApp := func(name, level string) (*App, *config.Manager, *localLogModule) {
		mod := &localLogModule{writers: map[string]*localLogWriter{}}
		cfg := map[string]any{
			"yggdrasil": map[string]any{
				"observability": map[string]any{
					"logging": map[string]any{"level": level, "outputs": []any{
						map[string]any{"type": "json", "writer": map[string]any{"type": "capture"}},
						map[string]any{
							"type":   "text",
							"level":  "error",
							"writer": map[string]any{"type": "capture"},
						},
					}},
				},
			},
		}
		a, m := newInitializedAppWithConfig(t, name, cfg, WithModules(mod))
		t.Cleanup(func() { require.NoError(t, a.Stop(ctx)) })
		return a, m, mod
	}
	a, manager, first := makeApp("local-first", "info")
	other, _, second := makeApp("local-second", "error")
	derived := a.runtimeLogger().With("component", "held").WithGroup("request")
	derived.Info("first")
	require.Contains(t, first.writers["output-0"].String(), "first")
	require.Empty(t, first.writers["output-1"].String())
	other.runtimeLogger().Info("other-filtered")
	require.Empty(t, second.writers["output-0"].String())
	a.mu.Lock()
	a.state = lifecycleStateRunning
	a.explicitBundleInstalled = true
	a.mu.Unlock()
	require.NoError(
		t,
		manager.LoadLayer(
			"level",
			config.PriorityOverride,
			memory.NewSource(
				"level",
				map[string]any{
					"yggdrasil": map[string]any{
						"observability": map[string]any{
							"logging": map[string]any{"level": "debug"},
						},
					},
				},
			),
		),
	)
	require.NoError(t, a.Reload(ctx))
	derived.Debug("updated")
	require.Contains(t, first.writers["output-0"].String(), "updated")
	require.NotContains(t, first.writers["output-1"].String(), "updated")
	require.Equal(t, int32(2), first.builds.Load())
	require.False(t, other.runtimeLogger().Enabled(ctx, slog.LevelInfo))
	require.NoError(
		t,
		manager.LoadLayer(
			"structure",
			config.PriorityOverride,
			memory.NewSource(
				"structure",
				map[string]any{
					"yggdrasil": map[string]any{
						"observability": map[string]any{
							"logging": map[string]any{
								"outputs": []any{map[string]any{"type": "text"}},
							},
						},
					},
				},
			),
		),
	)
	requireAssemblyErrorCode(t, a.Reload(ctx), yassembly.ErrReloadRequiresRestart)
	require.Equal(t, int32(2), first.builds.Load())
	require.NoError(t, a.Stop(ctx))
	require.NoError(t, a.Stop(ctx))
	for _, writer := range first.writers {
		require.Equal(t, int32(1), writer.closes.Load())
	}
}

type countingLogExporter struct{ received atomic.Int64 }

func (e *countingLogExporter) Export(_ context.Context, records []sdklog.Record) error {
	e.received.Add(int64(len(records)))
	return nil
}
func (*countingLogExporter) ForceFlush(context.Context) error { return nil }
func (*countingLogExporter) Shutdown(context.Context) error   { return nil }

func BenchmarkLoggingStandard(b *testing.B) {
	for _, count := range []int{1, 2} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			handlers := make([]slog.Handler, count)
			for i := range handlers {
				handlers[i] = slog.NewJSONHandler(
					io.Discard,
					&slog.HandlerOptions{Level: slog.LevelInfo},
				)
			}
			handler := handlers[0]
			if count > 1 {
				handler = slog.NewMultiHandler(handlers...)
			}
			l := slog.New(handler)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				l.LogAttrs(
					context.Background(),
					slog.LevelInfo,
					"bench",
					slog.Int("id", i),
					slog.String("name", "worker"),
					slog.Bool("enabled", true),
				)
			}
		})
	}
}

func BenchmarkLoggingOTel(b *testing.B) {
	for _, batch := range []bool{false, true} {
		for _, wrapped := range []bool{false, true} {
			b.Run(fmt.Sprintf("batch=%t/framework=%t", batch, wrapped), func(b *testing.B) {
				exporter := &countingLogExporter{}
				var processor sdklog.Processor = sdklog.NewSimpleProcessor(exporter)
				if batch {
					processor = sdklog.NewBatchProcessor(exporter)
				}
				provider := sdklog.NewLoggerProvider(sdklog.WithProcessor(processor))
				var handler slog.Handler = otelslog.NewHandler("benchmark", otelslog.WithLoggerProvider(provider))
				if wrapped {
					handler = &otelLevelHandler{level: &slog.LevelVar{}, base: handler}
				}
				l := slog.New(handler)
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					l.LogAttrs(context.Background(), slog.LevelInfo, "bench", slog.Int("id", i))
					if batch && i%512 == 511 {
						b.StopTimer()
						require.NoError(b, provider.ForceFlush(context.Background()))
						b.StartTimer()
					}
				}
				b.StopTimer()
				require.NoError(b, provider.Shutdown(context.Background()))
				b.ReportMetric(100*float64(exporter.received.Load())/float64(b.N), "delivery%")
				b.ReportMetric(float64(exporter.received.Load()), "received")
				b.ReportMetric(float64(int64(b.N)-exporter.received.Load()), "lost")
			})
		}
	}
	b.Run("filtered", func(b *testing.B) {
		exporter := &countingLogExporter{}
		provider := sdklog.NewLoggerProvider(
			sdklog.WithProcessor(sdklog.NewSimpleProcessor(exporter)),
		)
		level := &slog.LevelVar{}
		level.Set(slog.LevelError)
		logger := slog.New(
			&otelLevelHandler{
				level: level,
				base:  otelslog.NewHandler("filtered", otelslog.WithLoggerProvider(provider)),
			},
		)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			logger.Info("filtered")
		}
		b.StopTimer()
		require.NoError(b, provider.Shutdown(context.Background()))
		require.Zero(b, exporter.received.Load())
	})
}

func TestLoggingLegacySnapshotDefaultWriter(t *testing.T) {
	snapshot := &Snapshot{
		LoggerHandlerBuilders: map[string]logger.HandlerBuilder{
			"text": func(writer string, _ map[string]any) (slog.Handler, error) {
				require.Equal(t, "default", writer)
				return slog.NewTextHandler(io.Discard, nil), nil
			},
		},
	}
	handler, err := snapshot.BuildDefaultLoggerHandler()
	require.NoError(t, err)
	require.NotNil(t, handler)
}

func TestLoggingPartialPreparationClosesOwnedResources(t *testing.T) {
	local := &localLogModule{writers: map[string]*localLogWriter{}, failName: "output-2"}
	capture := &logCapture{}
	native := &nativeLogModule{capture: capture}
	cfg := nativeLogConfig("info", false)
	cfg["yggdrasil"].(map[string]any)["observability"].(map[string]any)["logging"].(map[string]any)["outputs"] = []any{
		map[string]any{"type": "json", "writer": map[string]any{"type": "capture"}},
		map[string]any{"type": "otel", "provider": "test-logs"},
		map[string]any{"type": "text", "writer": map[string]any{"type": "capture"}},
	}
	a, _ := newTestAppWithConfig(t, "partial-log-failure", cfg, WithModules(local, native))
	require.ErrorContains(t, a.Prepare(context.Background()), "writer failed")
	require.Equal(t, int32(1), capture.shutdowns.Load())
	require.Equal(t, int32(1), local.writers["output-0"].closes.Load())
	require.NoError(t, a.Stop(context.Background()))
	require.Equal(t, int32(1), capture.shutdowns.Load())
	require.Equal(t, int32(1), local.writers["output-0"].closes.Load())
}
