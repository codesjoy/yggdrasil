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
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	yassembly "github.com/codesjoy/yggdrasil/v3/assembly"
	"github.com/codesjoy/yggdrasil/v3/config"
	"github.com/codesjoy/yggdrasil/v3/config/source/memory"
	"github.com/codesjoy/yggdrasil/v3/discovery/registry"
	"github.com/codesjoy/yggdrasil/v3/discovery/resolver"
	internalidentity "github.com/codesjoy/yggdrasil/v3/internal/identity"
	"github.com/codesjoy/yggdrasil/v3/internal/remotelog"
	"github.com/codesjoy/yggdrasil/v3/internal/settings"
	"github.com/codesjoy/yggdrasil/v3/module"
	"github.com/codesjoy/yggdrasil/v3/observability/logger"
	xotel "github.com/codesjoy/yggdrasil/v3/observability/otel"
	"github.com/codesjoy/yggdrasil/v3/observability/stats"
	remote "github.com/codesjoy/yggdrasil/v3/transport"
	"github.com/codesjoy/yggdrasil/v3/transport/runtime/client/balancer"
)

func TestAppNewClientUsesAppScopedRuntimeInsteadOfGlobalStores(t *testing.T) {
	app, _ := newTestAppWithConfig(t, "app-scoped-client", map[string]any{
		"yggdrasil": map[string]any{
			"clients": map[string]any{
				"services": map[string]any{
					"svc": map[string]any{
						"remote": map[string]any{
							"endpoints": []any{
								map[string]any{
									"address":  "127.0.0.1:18080",
									"protocol": "http",
								},
							},
						},
					},
				},
			},
			"transports": map[string]any{
				"grpc": map[string]any{
					"client": map[string]any{},
					"server": map[string]any{},
				},
				"http": map[string]any{
					"client": map[string]any{},
					"server": map[string]any{},
				},
			},
		},
	})
	t.Cleanup(func() { _ = app.Stop(context.Background()) })

	cli, err := app.NewClient(context.Background(), "svc")
	require.NoError(t, err)
	require.NotNil(t, cli)

	snapshot := app.currentRuntimeSnapshot()
	require.NotNil(t, snapshot)
	require.Len(t, snapshot.ClientSettings("svc").Remote.Endpoints, 1)
	require.NotNil(t, snapshot.TransportClientProvider("http"))
}

type moduleResolver struct{ resolverName string }

func (r *moduleResolver) AddWatch(string, resolver.Client) error { return nil }
func (r *moduleResolver) DelWatch(string, resolver.Client) error { return nil }
func (r *moduleResolver) Type() string                           { return r.resolverName }

func moduleResolverCapability(provider string) module.Capability {
	return module.Capability{
		Spec: module.CapabilitySpec{
			Name:        "discovery.resolver.provider",
			Cardinality: module.NamedOne,
			Type:        reflect.TypeOf((*resolver.Provider)(nil)).Elem(),
		},
		Name: provider,
		Value: resolver.NewProvider(
			provider,
			func(name string) (resolver.Resolver, error) {
				return &moduleResolver{resolverName: name}, nil
			},
		),
	}
}

type resolverCapabilityModule struct{}

func (resolverCapabilityModule) Name() string { return "test.resolver.capability" }

func (resolverCapabilityModule) Capabilities() []module.Capability {
	return []module.Capability{moduleResolverCapability("module-resolver")}
}

type activationLifecycleModule struct {
	name         string
	dependencies []string
	capabilities []module.Capability
	inits        atomic.Int32
}

func (m *activationLifecycleModule) Name() string {
	return m.name
}

func (m *activationLifecycleModule) DependsOn() []string {
	return append([]string(nil), m.dependencies...)
}

func (m *activationLifecycleModule) Capabilities() []module.Capability {
	return append([]module.Capability(nil), m.capabilities...)
}

func (m *activationLifecycleModule) Init(context.Context, config.View) error {
	m.inits.Add(1)
	return nil
}

func TestModuleSuppliedResolverProviderIsUsedByRuntimeSnapshotAndClient(t *testing.T) {
	app, _ := newInitializedAppWithConfig(t, "module-resolver-client", map[string]any{
		"yggdrasil": map[string]any{
			"clients": map[string]any{
				"services": map[string]any{
					"svc": map[string]any{
						"resolver": "svc",
					},
				},
			},
			"discovery": map[string]any{
				"resolvers": map[string]any{
					"svc": map[string]any{
						"type": "module-resolver",
					},
				},
			},
			"transports": map[string]any{
				"grpc": map[string]any{
					"client": map[string]any{},
					"server": map[string]any{},
				},
				"http": map[string]any{
					"client": map[string]any{},
					"server": map[string]any{},
				},
			},
		},
	},
		WithModules(resolverCapabilityModule{}),
		WithPlanOverrides(yassembly.EnableModule("test.resolver.capability")),
	)
	t.Cleanup(func() { _ = app.Stop(context.Background()) })
	snapshot := app.currentRuntimeSnapshot()
	require.NotNil(t, snapshot)

	resolvedResolver, err := snapshot.NewResolver("svc")
	require.NoError(t, err)
	require.NotNil(t, resolvedResolver)
	require.Equal(t, "svc", resolvedResolver.Type())

	cli, err := app.NewClient(context.Background(), "svc")
	require.NoError(t, err)
	require.NotNil(t, cli)

	diag := app.hub.Diagnostics()
	binding := findBindingDiag(t, diag, "discovery.resolver.provider")
	require.Equal(t, []string{"module-resolver"}, binding.Requested)
	require.Equal(t, []string{"module-resolver"}, binding.Resolved)
}

func TestModuleSuppliedResolverProviderIsPulledByExplicitConfig(t *testing.T) {
	app, _ := newInitializedAppWithConfig(t, "module-resolver-pull", map[string]any{
		"yggdrasil": map[string]any{
			"clients": map[string]any{
				"services": map[string]any{
					"svc": map[string]any{
						"resolver": "svc",
					},
				},
			},
			"discovery": map[string]any{
				"resolvers": map[string]any{
					"svc": map[string]any{
						"type": "module-resolver",
					},
				},
			},
		},
	}, WithModules(resolverCapabilityModule{}))
	t.Cleanup(func() { _ = app.Stop(context.Background()) })

	snapshot := app.currentRuntimeSnapshot()
	require.NotNil(t, snapshot)
	resolvedResolver, err := snapshot.NewResolver("svc")
	require.NoError(t, err)
	require.NotNil(t, resolvedResolver)
	require.Equal(t, "svc", resolvedResolver.Type())

	diag := app.hub.Diagnostics()
	require.Contains(t, diag.Topology, "test.resolver.capability")
	binding := findBindingDiag(t, diag, "discovery.resolver.provider")
	require.Equal(t, []string{"module-resolver"}, binding.Requested)
	require.Equal(t, []string{"module-resolver"}, binding.Resolved)
}

func TestExplicitActivationInitializesModuleAndDependencyOnly(t *testing.T) {
	owner := &activationLifecycleModule{
		name:         "test.resolver.owner",
		dependencies: []string{"test.resolver.dependency"},
		capabilities: []module.Capability{moduleResolverCapability("module-resolver")},
	}
	dependency := &activationLifecycleModule{name: "test.resolver.dependency"}
	unreferenced := &activationLifecycleModule{name: "test.resolver.unreferenced"}
	app, _ := newInitializedAppWithConfig(t, "explicit-activation-lifecycle", map[string]any{
		"yggdrasil": map[string]any{
			"discovery": map[string]any{
				"resolvers": map[string]any{
					"module": map[string]any{"type": "module-resolver"},
				},
			},
		},
	}, WithModules(owner, dependency, unreferenced))
	t.Cleanup(func() { _ = app.Stop(context.Background()) })

	diag := app.hub.Diagnostics()
	require.Contains(t, diag.Topology, owner.Name())
	require.Contains(t, diag.Topology, dependency.Name())
	require.NotContains(t, diag.Topology, unreferenced.Name())
	require.Equal(t, int32(1), owner.inits.Load())
	require.Equal(t, int32(1), dependency.inits.Load())
	require.Equal(t, int32(0), unreferenced.inits.Load())
}

func TestReloadExplicitActivationChangesModulesAndRequiresRestart(t *testing.T) {
	activated := &activationLifecycleModule{
		name:         "test.reload.activated",
		capabilities: []module.Capability{moduleResolverCapability("reload-resolver")},
	}
	app, manager := newInitializedAppWithConfig(
		t,
		"reload-explicit-activation",
		map[string]any{"yggdrasil": map[string]any{}},
		WithModules(activated),
	)
	t.Cleanup(func() { _ = app.Stop(context.Background()) })
	app.mu.Lock()
	app.state = lifecycleStateRunning
	app.mu.Unlock()

	require.NoError(t, manager.LoadLayer(
		"resolver-activation",
		config.PriorityOverride,
		memory.NewSource("resolver-activation", map[string]any{
			"yggdrasil": map[string]any{
				"discovery": map[string]any{
					"resolvers": map[string]any{
						"reload": map[string]any{"type": "reload-resolver"},
					},
				},
			},
		}),
	))
	requireAssemblyErrorCode(
		t,
		app.Reload(context.Background()),
		yassembly.ErrReloadRequiresRestart,
	)

	app.mu.Lock()
	diff := app.lastSpecDiff
	app.mu.Unlock()
	require.NotNil(t, diff)
	require.True(t, diff.HasChanges)
	require.Contains(t, diff.AffectedDomains, "modules")
	require.Contains(t, diff.Modules, yassembly.ModuleDiffEntry{
		Name:   activated.Name(),
		Action: "added",
		Reasons: []string{
			"enabled by explicit_config capability \"discovery.resolver.provider\" provider \"reload-resolver\"",
		},
		Kind:   "module",
		Source: "user",
	})
	require.Equal(t, int32(0), activated.inits.Load())
}

func TestRuntimeAppliesLoggingFromResolvedSettings(t *testing.T) {
	oldDefault := slog.Default()
	oldRemote := remotelog.Logger()
	app, _ := newInitializedAppWithConfig(t, "logger-runtime", map[string]any{
		"yggdrasil": map[string]any{
			"logging": map[string]any{
				"writers": map[string]any{
					"default": map[string]any{"type": "console"},
				},
				"handlers": map[string]any{
					"default": map[string]any{
						"type":   "text",
						"writer": "default",
						"config": map[string]any{"level": "info"},
					},
				},
				"remote_level": "error",
			},
		},
	})
	t.Cleanup(func() { _ = app.Stop(context.Background()) })

	snapshot := app.currentRuntimeSnapshot()
	require.NotNil(t, snapshot)
	_, err := snapshot.BuildDefaultLoggerHandler()
	require.NoError(t, err)

	require.Same(t, oldDefault, slog.Default())
	require.Same(t, oldRemote, remotelog.Logger())
	require.True(t, snapshot.Logger.Handler().Enabled(context.Background(), slog.LevelInfo))
	require.False(t, snapshot.RemoteLogger.Handler().Enabled(context.Background(), slog.LevelInfo))
	require.True(t, snapshot.RemoteLogger.Handler().Enabled(context.Background(), slog.LevelError))
}

type shutdownTracerProvider struct {
	trace.TracerProvider
	shutdowns *int32
}

func (p *shutdownTracerProvider) Shutdown(context.Context) error {
	atomic.AddInt32(p.shutdowns, 1)
	return nil
}

type shutdownMeterProvider struct {
	metric.MeterProvider
	shutdowns *int32
}

func (p *shutdownMeterProvider) Shutdown(context.Context) error {
	atomic.AddInt32(p.shutdowns, 1)
	return nil
}

func TestApplyRuntimeAdapters_ShutsDownPreviousTracerAndMeterProviders(t *testing.T) {
	var tracerShutdowns int32
	var meterShutdowns int32

	buildSnapshot := func(tracerName, meterName string) *Snapshot {
		return &Snapshot{
			Resolved: settings.Resolved{
				Logging: logger.Settings{
					Handlers: map[string]logger.HandlerSpec{
						"default": {
							Type:   "text",
							Writer: "default",
						},
					},
					Writers: map[string]logger.WriterSpec{
						"default": {Type: "console"},
					},
					RemoteLevel: "error",
				},
				Telemetry: settings.Telemetry{
					Tracer: tracerName,
					Meter:  meterName,
				},
			},
			LoggerHandlerBuilders: map[string]logger.HandlerBuilder{
				"text": func(string, map[string]any) (slog.Handler, error) {
					return slog.NewTextHandler(io.Discard, nil), nil
				},
			},
			TracerProviderBuilders: map[string]xotel.TracerProviderBuilder{
				tracerName: func(string) trace.TracerProvider {
					return &shutdownTracerProvider{
						TracerProvider: tracenoop.NewTracerProvider(),
						shutdowns:      &tracerShutdowns,
					}
				},
			},
			MeterProviderBuilders: map[string]xotel.MeterProviderBuilder{
				meterName: func(string) metric.MeterProvider {
					return &shutdownMeterProvider{
						MeterProvider: metricnoop.NewMeterProvider(),
						shutdowns:     &meterShutdowns,
					}
				},
			},
		}
	}

	app := &App{}
	require.NoError(t, app.applyRuntimeAdapters(buildSnapshot("tracer-a", "meter-a")))
	require.NoError(t, app.applyRuntimeAdapters(buildSnapshot("tracer-b", "meter-b")))

	require.Equal(t, int32(1), atomic.LoadInt32(&tracerShutdowns))
	require.Equal(t, int32(1), atomic.LoadInt32(&meterShutdowns))
	require.NoError(t, app.shutdownRuntimeAdapters(context.Background()))
	require.Equal(t, int32(2), atomic.LoadInt32(&tracerShutdowns))
	require.Equal(t, int32(2), atomic.LoadInt32(&meterShutdowns))
}

func TestRollbackRuntimeAdaptersRestoresOldProviders(t *testing.T) {
	var oldTracerShutdowns int32
	var oldMeterShutdowns int32
	var newTracerShutdowns int32
	var newMeterShutdowns int32

	oldSnapshot := &Snapshot{Resolved: settings.Resolved{Mode: "old"}}
	newSnapshot := &Snapshot{Resolved: settings.Resolved{Mode: "new"}}
	app := &App{
		runtimeSnapshot: oldSnapshot,
		tracerShutdown: func(context.Context) error {
			atomic.AddInt32(&oldTracerShutdowns, 1)
			return nil
		},
		meterShutdown: func(context.Context) error {
			atomic.AddInt32(&oldMeterShutdowns, 1)
			return nil
		},
	}
	app.setRuntimeSnapshot(oldSnapshot)
	prepared := &preparedRuntimeAdapters{
		snapshot: newSnapshot,
		tracerShutdown: func(context.Context) error {
			atomic.AddInt32(&newTracerShutdowns, 1)
			return nil
		},
		meterShutdown: func(context.Context) error {
			atomic.AddInt32(&newMeterShutdowns, 1)
			return nil
		},
	}

	require.NoError(t, app.activateRuntimeAdapters(prepared))
	require.Same(t, newSnapshot, app.currentRuntimeSnapshot())
	require.NoError(t, app.rollbackRuntimeAdapters(prepared))
	require.Same(t, oldSnapshot, app.currentRuntimeSnapshot())
	require.Equal(t, int32(1), atomic.LoadInt32(&newTracerShutdowns))
	require.Equal(t, int32(1), atomic.LoadInt32(&newMeterShutdowns))
	require.Zero(t, atomic.LoadInt32(&oldTracerShutdowns))
	require.Zero(t, atomic.LoadInt32(&oldMeterShutdowns))

	require.NoError(t, app.shutdownRuntimeAdapters(context.Background()))
	require.Equal(t, int32(1), atomic.LoadInt32(&oldTracerShutdowns))
	require.Equal(t, int32(1), atomic.LoadInt32(&oldMeterShutdowns))
}

func TestSnapshotReturnsDetachedCopy(t *testing.T) {
	app, _ := newInitializedAppWithConfig(t, "snapshot-copy", minimalV3Config("grpc"))
	t.Cleanup(func() { _ = app.Stop(context.Background()) })

	first := app.Snapshot()
	require.NotNil(t, first)
	first.TransportClientProviders["detached"] = nil

	second := app.Snapshot()
	require.NotNil(t, second)
	require.NotSame(t, first, second)
	require.NotContains(t, second.TransportClientProviders, "detached")
}

func TestRuntimeLookupReadsCurrentSnapshot(t *testing.T) {
	app := newTestApp(t, "dynamic-runtime-lookup")
	rt := newRuntimeSurface(app)
	loggerA := slog.New(slog.NewTextHandler(io.Discard, nil))
	loggerB := slog.New(slog.NewTextHandler(io.Discard, nil))
	tracerA := tracenoop.NewTracerProvider()
	tracerB := tracenoop.NewTracerProvider()
	meterA := metricnoop.NewMeterProvider()
	meterB := metricnoop.NewMeterProvider()

	app.setRuntimeSnapshot(&Snapshot{
		Identity:       publicIdentity(internalidentity.Identity{AppName: "a"}),
		Logger:         loggerA,
		TracerProvider: tracerA,
		MeterProvider:  meterA,
	})

	var gotLogger *slog.Logger
	require.NoError(t, rt.Lookup(&gotLogger))
	require.Same(t, loggerA, gotLogger)
	var gotTracer trace.TracerProvider
	require.NoError(t, rt.Lookup(&gotTracer))
	require.Equal(t, tracerA, gotTracer)
	var gotMeter metric.MeterProvider
	require.NoError(t, rt.Lookup(&gotMeter))
	require.Equal(t, meterA, gotMeter)
	var gotIdentity Identity
	require.NoError(t, rt.Lookup(&gotIdentity))
	require.Equal(t, "a", gotIdentity.AppName)

	app.setRuntimeSnapshot(&Snapshot{
		Identity:       publicIdentity(internalidentity.Identity{AppName: "b"}),
		Logger:         loggerB,
		TracerProvider: tracerB,
		MeterProvider:  meterB,
	})
	require.NoError(t, rt.Lookup(&gotLogger))
	require.Same(t, loggerB, gotLogger)
	require.NoError(t, rt.Lookup(&gotTracer))
	require.Equal(t, tracerB, gotTracer)
	require.NoError(t, rt.Lookup(&gotMeter))
	require.Equal(t, meterB, gotMeter)
	require.NoError(t, rt.Lookup(&gotIdentity))
	require.Equal(t, "b", gotIdentity.AppName)
}

// --- runtimeShutdown ---

type shutdownable struct {
	called bool
}

func (s *shutdownable) Shutdown(_ context.Context) error {
	s.called = true
	return nil
}

type closable struct {
	called bool
}

func (c *closable) Close() error {
	c.called = true
	return nil
}

func TestRuntimeShutdown(t *testing.T) {
	t.Run("Shutdown interface", func(t *testing.T) {
		s := &shutdownable{}
		fn := runtimeShutdown(s)
		require.NotNil(t, fn)
		require.NoError(t, fn(context.Background()))
		assert.True(t, s.called)
	})

	t.Run("Closer interface", func(t *testing.T) {
		c := &closable{}
		fn := runtimeShutdown(c)
		require.NotNil(t, fn)
		require.NoError(t, fn(context.Background()))
		assert.True(t, c.called)
	})

	t.Run("non-matching type returns nil", func(t *testing.T) {
		fn := runtimeShutdown("string")
		assert.Nil(t, fn)
	})

	t.Run("nil returns nil", func(t *testing.T) {
		fn := runtimeShutdown(nil)
		assert.Nil(t, fn)
	})
}

// --- stage/commit/rollback foundation snapshot ---

func TestApp_StageCommitRollbackFoundationSnapshot(t *testing.T) {
	t.Run("stage and commit lifecycle", func(t *testing.T) {
		app := newTestApp(t, "test")
		snap := &Snapshot{Resolved: settings.Resolved{}}

		app.stageFoundationSnapshot(snap)
		assert.Equal(t, snap, app.preparedFoundationSnapshot)

		app.commitFoundationSnapshot(snap)
		assert.Equal(t, snap, app.foundationSnapshot)
		assert.Nil(t, app.preparedFoundationSnapshot)
	})

	t.Run("stage and rollback lifecycle", func(t *testing.T) {
		app := newTestApp(t, "test")
		snap := &Snapshot{Resolved: settings.Resolved{}}

		app.stageFoundationSnapshot(snap)
		assert.Equal(t, snap, app.preparedFoundationSnapshot)

		app.rollbackFoundationSnapshotTransaction(snap, nil, false)
		assert.Nil(t, app.preparedFoundationSnapshot)
	})

	t.Run("rollback different snapshot is no-op", func(t *testing.T) {
		app := newTestApp(t, "test")
		snap1 := &Snapshot{Resolved: settings.Resolved{Mode: "1"}}
		snap2 := &Snapshot{Resolved: settings.Resolved{Mode: "2"}}

		app.stageFoundationSnapshot(snap1)
		app.rollbackFoundationSnapshotTransaction(snap2, nil, false)
		assert.Equal(t, snap1, app.preparedFoundationSnapshot)
	})

	t.Run("transaction rollback restores a committed snapshot", func(t *testing.T) {
		app := newTestApp(t, "test")
		previous := &Snapshot{Resolved: settings.Resolved{Mode: "previous"}}
		next := &Snapshot{Resolved: settings.Resolved{Mode: "next"}}
		app.foundationSnapshot = previous
		app.stageFoundationSnapshot(next)

		committer := &foundationRuntimeCommitter{app: app, next: next}
		require.NoError(t, committer.Commit(context.Background()))
		require.Same(t, next, app.foundationSnapshot)
		require.NoError(t, committer.Commit(context.Background()))
		require.NoError(t, committer.Rollback(context.Background()))
		require.Same(t, previous, app.foundationSnapshot)
		require.NoError(t, committer.Rollback(context.Background()))
	})
}

// --- initRegistry ---

func TestApp_InitRegistry(t *testing.T) {
	t.Run("nil app returns without panic", func(t *testing.T) {
		var app *App
		app.initRegistry()
	})

	t.Run("nil opts returns without panic", func(t *testing.T) {
		app := &App{}
		app.initRegistry()
	})

	t.Run("nil snapshot returns without panic", func(t *testing.T) {
		app := newTestApp(t, "test")
		require.NoError(t, app.initRegistry())
	})

	t.Run("configured missing provider returns error", func(t *testing.T) {
		app := newTestApp(t, "test")
		app.setRuntimeSnapshot(&Snapshot{
			Resolved: settings.Resolved{
				Discovery: settings.Discovery{
					Registry: registry.Spec{Type: "missing"},
				},
			},
		})
		err := app.initRegistry()
		require.Error(t, err)
	})
}

func TestPrepareFailsForMissingServerInterceptor(t *testing.T) {
	configData := minimalV3Config("grpc")
	configData["yggdrasil"].(map[string]any)["server"].(map[string]any)["interceptors"] = map[string]any{
		"unary": []any{"missing"},
	}
	app, err := New(
		"missing-server-interceptor",
		WithConfigManager(newTestManager(t, configData)),
	)
	require.NoError(t, err)
	err = app.Prepare(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "missing")
}

func TestPrepareFailsForMissingRESTMiddleware(t *testing.T) {
	configData := minimalV3Config("grpc")
	configData["yggdrasil"].(map[string]any)["transports"].(map[string]any)["http"] = map[string]any{
		"rest": map[string]any{
			"host": "127.0.0.1",
			"port": 0,
			"middleware": map[string]any{
				"all": []any{"missing"},
			},
		},
	}
	app, err := New(
		"missing-rest-middleware",
		WithConfigManager(newTestManager(t, configData)),
	)
	require.NoError(t, err)
	err = app.Prepare(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "missing")
}

// --- foundationSnapshotForRuntime ---

func TestApp_FoundationSnapshotForRuntime(t *testing.T) {
	t.Run("prefers prepared snapshot", func(t *testing.T) {
		app := newTestApp(t, "test")
		prepared := &Snapshot{
			Resolved: settings.Resolved{Mode: "prepared"},
		}
		foundation := &Snapshot{
			Resolved: settings.Resolved{Mode: "foundation"},
		}

		app.stageFoundationSnapshot(prepared)
		app.commitFoundationSnapshot(foundation)

		result := app.foundationSnapshotForRuntime()
		assert.Equal(t, "prepared", result.Resolved.Mode)
	})

	t.Run("falls back to foundation snapshot", func(t *testing.T) {
		app := newTestApp(t, "test")
		foundation := &Snapshot{
			Resolved: settings.Resolved{Mode: "foundation"},
		}

		app.commitFoundationSnapshot(foundation)

		result := app.foundationSnapshotForRuntime()
		assert.Equal(t, "foundation", result.Resolved.Mode)
	})

	t.Run("falls back to runtime snapshot", func(t *testing.T) {
		app := newTestApp(t, "test")
		runtimeSnap := &Snapshot{
			Resolved: settings.Resolved{Mode: "runtime"},
		}

		app.setRuntimeSnapshot(runtimeSnap)

		result := app.foundationSnapshotForRuntime()
		assert.Equal(t, "runtime", result.Resolved.Mode)
	})
}

// --- runtimeRequiresRestart ---

func TestRuntimeRequiresRestart(t *testing.T) {
	t.Run("nil snapshots return false", func(t *testing.T) {
		assert.False(t, runtimeRequiresRestart(nil, nil))
		assert.False(t, runtimeRequiresRestart(nil, &Snapshot{}))
		assert.False(t, runtimeRequiresRestart(&Snapshot{}, nil))
	})

	t.Run("identical snapshots return false", func(t *testing.T) {
		current := &Snapshot{Resolved: settings.Resolved{}}
		next := &Snapshot{Resolved: settings.Resolved{}}
		assert.False(t, runtimeRequiresRestart(current, next))
	})

	t.Run("different server settings return true", func(t *testing.T) {
		current := &Snapshot{Resolved: settings.Resolved{}}
		next := &Snapshot{Resolved: settings.Resolved{}}
		next.Resolved.Server.Transports = []string{"grpc"}
		assert.True(t, runtimeRequiresRestart(current, next))
	})

	t.Run("different discovery return true", func(t *testing.T) {
		current := &Snapshot{Resolved: settings.Resolved{}}
		next := &Snapshot{Resolved: settings.Resolved{}}
		next.Resolved.Discovery.Registry.Type = "multi_registry"
		assert.True(t, runtimeRequiresRestart(current, next))
	})
}

// --- Transport providers from snapshot ---

func TestRuntimeSnapshotTransportProvidersBuildClientsAndServersFromExplicitBuilders(t *testing.T) {
	app, _ := newInitializedAppWithConfig(t, "runtime-transport-providers", map[string]any{
		"yggdrasil": map[string]any{
			"server": map[string]any{
				"transports": []any{"grpc", "http"},
			},
			"clients": map[string]any{
				"services": map[string]any{
					"svc": map[string]any{
						"remote": map[string]any{
							"endpoints": []any{
								map[string]any{
									"address":  "127.0.0.1:18080",
									"protocol": "http",
								},
							},
						},
					},
				},
			},
			"transports": map[string]any{
				"grpc": map[string]any{
					"client": map[string]any{
						"transport": map[string]any{
							"security_profile": "insecure-default",
						},
					},
					"server": map[string]any{},
				},
				"security": map[string]any{
					"profiles": map[string]any{
						"insecure-default": map[string]any{"type": "insecure"},
					},
				},
				"http": map[string]any{
					"client": map[string]any{},
					"server": map[string]any{},
				},
			},
		},
	})
	t.Cleanup(func() { _ = app.Stop(context.Background()) })

	snapshot := app.currentRuntimeSnapshot()
	require.NotNil(t, snapshot)

	for _, protocol := range []string{"grpc", "http"} {
		serverProvider := snapshot.TransportServerProvider(protocol)
		require.NotNil(t, serverProvider)
		server, err := serverProvider.NewServer(func(remote.ServerStream) {})
		require.NoError(t, err)
		require.Equal(t, protocol, server.Info().Protocol)

		clientProvider := snapshot.TransportClientProvider(protocol)
		require.NotNil(t, clientProvider)
		client, err := clientProvider.NewClient(
			context.Background(),
			"svc",
			resolver.BaseEndpoint{Protocol: protocol, Address: "127.0.0.1:65535"},
			stats.NoOpHandler,
			nil,
		)
		require.NoError(t, err)
		require.Equal(t, protocol, client.Protocol())
		require.NoError(t, client.Close())
	}
}

func TestNewClientConcurrentWithStop(t *testing.T) {
	data := minimalV3Config("grpc")
	data["yggdrasil"].(map[string]any)["clients"] = map[string]any{
		"services": map[string]any{
			"svc": map[string]any{
				"remote": map[string]any{
					"endpoints": []any{
						map[string]any{"address": "127.0.0.1:18080", "protocol": "http"},
					},
				},
			},
		},
	}
	a, _ := newInitializedAppWithConfig(t, "client-stop", data)
	t.Cleanup(func() { _ = a.Stop(context.Background()) })
	start := make(chan struct{})
	results := make(chan error, 16)
	var workers sync.WaitGroup
	for range 16 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			cli, err := a.NewClient(context.Background(), "svc")
			if err == nil {
				err = cli.Close()
			}
			results <- err
		}()
	}
	close(start)
	require.NoError(t, a.Stop(context.Background()))
	workers.Wait()
	close(results)
	for err := range results {
		if err != nil {
			require.ErrorIs(t, err, errRestartUnsupported)
		}
	}
	_, err := a.NewClient(context.Background(), "svc")
	require.ErrorIs(t, err, errRestartUnsupported)
}

func TestStopWaitsForClientConstructionBeforeClosingProviders(t *testing.T) {
	a, _ := newInitializedAppWithConfig(t, "blocked-client-stop", minimalV3Config("grpc"))
	t.Cleanup(func() { _ = a.Stop(context.Background()) })
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	buildErr := errors.New("synthetic builder error")
	candidate := a.currentRuntimeSnapshot().Copy()
	candidate.BalancerProviders[balancer.DefaultBalancerType] = balancer.NewProvider(
		balancer.DefaultBalancerType,
		func(string, string, balancer.Client) (balancer.Balancer, error) {
			close(entered)
			<-release
			return nil, buildErr
		},
	)
	a.setRuntimeSnapshot(candidate)
	clientDone := make(chan error, 1)
	go func() { _, err := a.NewClient(context.Background(), "svc"); clientDone <- err }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("client builder did not start")
	}
	stopDone := make(chan error, 1)
	go func() { stopDone <- a.Stop(context.Background()) }()
	select {
	case err := <-stopDone:
		t.Fatalf("Stop closed resources during client construction: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	unblock()
	require.ErrorIs(t, <-clientDone, buildErr)
	require.NoError(t, <-stopDone)
}

func TestMissingEndpointsIsNotRestart(t *testing.T) {
	a, m := newInitializedAppWithConfig(t, "no-endpoints", minimalV3Config("grpc"))
	defer m.Close()
	defer a.Stop(t.Context())
	_, err := a.NewClient(t.Context(), "missing")
	require.ErrorContains(t, err, "no endpoints provided")
	require.NotErrorIs(t, err, errRestartUnsupported)
}
