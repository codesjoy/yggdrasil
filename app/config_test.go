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
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	internalbootstrap "github.com/codesjoy/yggdrasil/v3/app/internal/bootstrap"
	yassembly "github.com/codesjoy/yggdrasil/v3/assembly"
	"github.com/codesjoy/yggdrasil/v3/config"
	configchain "github.com/codesjoy/yggdrasil/v3/config/chain"
	"github.com/codesjoy/yggdrasil/v3/config/source"
	"github.com/codesjoy/yggdrasil/v3/config/source/memory"
	configtest "github.com/codesjoy/yggdrasil/v3/config/testutil"
	"github.com/codesjoy/yggdrasil/v3/internal/settings"
	"github.com/codesjoy/yggdrasil/v3/module"
)

type recordingReloadModule struct {
	name   string
	count  atomic.Int32
	values chan string
}

func (m *recordingReloadModule) Name() string       { return m.name }
func (m *recordingReloadModule) ConfigPath() string { return "test" }
func (m *recordingReloadModule) PrepareReload(
	_ context.Context,
	view config.View,
) (module.ReloadCommitter, error) {
	var payload struct {
		Value string `mapstructure:"value"`
	}
	if err := view.Decode(&payload); err != nil {
		return nil, err
	}
	m.count.Add(1)
	if m.values != nil {
		select {
		case m.values <- payload.Value:
		default:
		}
	}
	return noOpReloadCommitter{}, nil
}

type watchableAppConfigSource struct {
	*mockConfigSource
	changes chan source.Data
}

func (s *watchableAppConfigSource) Watch() (<-chan source.Data, error) {
	return s.changes, nil
}

func TestResolveConfigPath(t *testing.T) {
	withTestFlagSet(t)

	path, explicit := internalbootstrap.ResolveConfigPath("")
	assert.Equal(t, defaultConfigPath, path)
	assert.False(t, explicit)

	configured := filepath.Join(t.TempDir(), "custom.yaml")
	path, explicit = internalbootstrap.ResolveConfigPath(configured)
	assert.Equal(t, configured, path)
	assert.True(t, explicit)

	explicitPath := filepath.Join(t.TempDir(), "explicit.yaml")
	os.Args = []string{"yggdrasil-test", "--yggdrasil-config=" + explicitPath}
	path, explicit = internalbootstrap.ResolveConfigPath(configured)
	assert.Equal(t, explicitPath, path)
	assert.True(t, explicit)
}

func TestInitLoadsConfigAndOptionSources(t *testing.T) {
	withTestFlagSet(t)
	prev := config.Default()
	t.Cleanup(func() { config.SetDefault(prev) })

	manager := config.NewManager()
	config.SetDefault(manager)

	dir := t.TempDir()
	chdir(t, dir)
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "config.yaml"),
		[]byte(
			`app:
  startup_order: bootstrap
yggdrasil:
  config:
    allow_file_override: true
    sources:
      - kind: file
        config: {path: ./config.override.yaml}
`,
		),
		0o600,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "config.override.yaml"),
		[]byte("app:\n  startup_order: declared\n"),
		0o600,
	))

	optionSource := &mockConfigSource{
		name: "option",
		data: map[string]any{"app": map[string]any{"startup_order": "option"}},
	}

	app := newTestApp(
		t,
		"config-order",
		WithConfigManager(manager),
		WithConfigSource("option", config.PriorityOverride, optionSource),
	)
	require.NoError(t, app.initializeLocked(context.Background()))

	var out struct {
		App struct {
			StartupOrder string `mapstructure:"startup_order"`
		} `mapstructure:"app"`
	}
	require.NoError(t, manager.Section("app").Decode(&out.App))
	assert.Equal(t, "option", out.App.StartupOrder)
}

func stageTestConfig(opts *options, logger *slog.Logger) error {
	return opts.configManager.LoadBatch(context.Background(), func(b *config.Batch) error {
		_, err := stageConfig(b, opts, logger)
		if err != nil {
			return err
		}
		_, err = internalbootstrap.CompileSnapshot(b.Snapshot())
		return err
	})
}

func TestInitWithoutConfigFileLoadsDefaultEnvAndFlagSources(t *testing.T) {
	withTestFlagSet(t)
	chdir(t, t.TempDir())
	t.Setenv("YGGDRASIL_MODE", "prod")
	t.Setenv("YGGDRASIL_SERVER_TRANSPORTS", "grpc,http")

	manager := config.NewManager()
	opts := &options{configManager: manager}
	require.NoError(t, stageTestConfig(opts, bootstrapRuntimeLogger))

	var out struct {
		Mode   string `mapstructure:"mode"`
		Server struct {
			Transports []string `mapstructure:"transports"`
		} `mapstructure:"server"`
	}
	require.NoError(t, manager.Section("yggdrasil").Decode(&out))
	assert.Equal(t, "prod", out.Mode)
	assert.Equal(t, []string{"grpc", "http"}, out.Server.Transports)
	assert.True(t, manager.Section("server").Empty())
}

func TestInitConfigChainUsesExplicitLogger(t *testing.T) {
	withTestFlagSet(t)
	chdir(t, t.TempDir())

	var explicit bytes.Buffer
	var global bytes.Buffer
	oldDefault := slog.Default()
	t.Cleanup(func() { slog.SetDefault(oldDefault) })
	slog.SetDefault(slog.New(slog.NewJSONHandler(&global, nil)))

	opts := &options{configManager: config.NewManager()}
	require.NoError(t, stageTestConfig(
		opts,
		slog.New(slog.NewJSONHandler(&explicit, nil)),
	))

	assert.Contains(t, explicit.String(), "loading default config sources")
	assert.Empty(t, global.String())
}

func TestInitLoadsBootstrapConfigSourcesFromEnv(t *testing.T) {
	withTestFlagSet(t)
	chdir(t, t.TempDir())
	t.Setenv("YGGDRASIL_CONFIG_SOURCES", "env:APP:env")
	t.Setenv("APP_NAME", "from-app-env")

	manager := config.NewManager()
	opts := &options{configManager: manager}
	require.NoError(t, stageTestConfig(opts, bootstrapRuntimeLogger))

	var out struct {
		Name string `mapstructure:"name"`
	}
	require.NoError(t, manager.Section("app").Decode(&out))
	assert.Equal(t, "from-app-env", out.Name)
}

func TestInitLoadsBootstrapConfigSourcesFromFlagAfterEnv(t *testing.T) {
	withTestFlagSet(t)
	chdir(t, t.TempDir())
	t.Setenv("YGGDRASIL_CONFIG_SOURCES", "env:APP:env")
	t.Setenv("APP_NAME", "from-env-declaration")
	t.Setenv("CLI_APP_NAME", "from-flag-declaration")
	os.Args = []string{
		"yggdrasil-test",
		`--yggdrasil-config-sources={"kind":"env","priority":"env","config":{"stripped_prefixes":["CLI"]}}`,
	}

	manager := config.NewManager()
	opts := &options{configManager: manager}
	require.NoError(t, stageTestConfig(opts, bootstrapRuntimeLogger))

	var out struct {
		Name string `mapstructure:"name"`
	}
	require.NoError(t, manager.Section("app").Decode(&out))
	assert.Equal(t, "from-flag-declaration", out.Name)
}

func TestInitExplicitMissingConfigStillFails(t *testing.T) {
	withTestFlagSet(t)
	chdir(t, t.TempDir())
	os.Args = []string{"yggdrasil-test", "--yggdrasil-config=missing.yaml"}

	opts := &options{configManager: config.NewManager()}
	require.Error(t, stageTestConfig(opts, bootstrapRuntimeLogger))
}

func TestInitWithConfigFileDoesNotLoadDefaultSources(t *testing.T) {
	withTestFlagSet(t)
	dir := t.TempDir()
	chdir(t, dir)
	t.Setenv("YGGDRASIL_MODE", "prod")
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "config.yaml"),
		[]byte("app:\n  name: from-file\n"),
		0o600,
	))

	manager := config.NewManager()
	opts := &options{configManager: manager}
	require.NoError(t, stageTestConfig(opts, bootstrapRuntimeLogger))

	var fw struct {
		Mode string `mapstructure:"mode"`
	}
	require.NoError(t, manager.Section("yggdrasil").Decode(&fw))
	assert.Empty(t, fw.Mode)
}

func TestInitBootstrapConfigSourcesEnvControlDoesNotPolluteSnapshot(t *testing.T) {
	withTestFlagSet(t)
	chdir(t, t.TempDir())
	t.Setenv("YGGDRASIL_CONFIG_SOURCES", "env:YGGDRASIL:env")
	t.Setenv("YGGDRASIL_MODE", "prod")

	manager := config.NewManager()
	opts := &options{configManager: manager}
	require.NoError(t, stageTestConfig(opts, bootstrapRuntimeLogger))

	var fw struct {
		Mode string `mapstructure:"mode"`
	}
	require.NoError(t, manager.Section("yggdrasil").Decode(&fw))
	assert.Equal(t, "prod", fw.Mode)
	assert.True(t, manager.Section("yggdrasil", "config", "sources").Empty())
}

type configSourceProviderModule struct{}

func (m configSourceProviderModule) Name() string { return "config-source-provider" }

func (m configSourceProviderModule) ConfigSourceBuilders() map[string]configchain.ContextBuilder {
	return map[string]configchain.ContextBuilder{
		"module": func(
			ctx configchain.BuildContext,
			spec configchain.SourceSpec,
		) (source.Source, config.Priority, error) {
			var bootstrap struct {
				Value string `mapstructure:"value"`
			}
			if err := ctx.Snapshot.Section("bootstrap").Decode(&bootstrap); err != nil {
				return nil, 0, err
			}
			return memory.NewSource("module", map[string]any{
				"app": map[string]any{
					"startup_order": bootstrap.Value + ":" + spec.Config["suffix"].(string),
				},
			}), config.PriorityRemote, nil
		},
	}
}

func TestInitLoadsModuleConfigSourceBuildersBeforeModuleInit(t *testing.T) {
	withTestFlagSet(t)

	dir := t.TempDir()
	chdir(t, dir)
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "config.yaml"),
		[]byte(
			"bootstrap:\n  value: base\n"+
				"yggdrasil:\n"+
				"  config:\n"+
				"    sources:\n"+
				"      - kind: module\n"+
				"        config:\n"+
				"          suffix: remote\n",
		),
		0o600,
	))

	manager := config.NewManager()
	app := newTestApp(
		t,
		"module-config-source",
		WithConfigManager(manager),
		WithModules(configSourceProviderModule{}),
	)
	require.NoError(t, app.initializeLocked(context.Background()))

	var out struct {
		StartupOrder string `mapstructure:"startup_order"`
	}
	require.NoError(t, manager.Section("app").Decode(&out))
	assert.Equal(t, "base:remote", out.StartupOrder)
	assert.Contains(t, app.opts.configSourceKinds, "module")
	assert.Contains(t, app.hub.Diagnostics().Topology, "config-source-provider")
}

func TestInitializeLocked_WithConfigManagerDoesNotChangeDefaultManager(t *testing.T) {
	withTestFlagSet(t)
	chdir(t, t.TempDir())

	prev := config.Default()
	defaultManager := config.NewManager()
	config.SetDefault(defaultManager)
	t.Cleanup(func() { config.SetDefault(prev) })

	app, customManager := newTestAppWithConfig(
		t,
		"config-manager-isolated",
		minimalV3Config("grpc"),
	)
	require.NoError(t, app.initializeLocked(context.Background()))

	assert.Same(t, customManager, app.opts.configManager)
	assert.Same(t, defaultManager, config.Default())
	assert.NotSame(t, customManager, config.Default())
}

func TestStopClosesManagedConfigSourcesOnce(t *testing.T) {
	withTestFlagSet(t)
	chdir(t, t.TempDir())

	var closeCount int32
	programmatic := &mockConfigSource{
		name:       "to-close",
		data:       map[string]any{},
		closeCount: &closeCount,
	}

	app := newTestApp(
		t,
		"close-sources",
		WithConfigSource("programmatic", config.PriorityOverride, programmatic),
	)
	require.NoError(t, app.initializeLocked(context.Background()))
	require.NoError(t, app.Stop(context.Background()))
	assert.Equal(t, int32(1), atomic.LoadInt32(&closeCount))
}

func TestStopClosesOwnedConfigManager(t *testing.T) {
	app := newTestApp(t, "owned-config-manager")
	require.NoError(t, app.initializeLocked(context.Background()))
	manager := app.opts.configManager
	require.True(t, app.opts.configManagerOwned)
	require.NoError(t, app.Stop(context.Background()))

	require.Error(t, manager.LoadLayer(
		"after-close",
		config.PriorityOverride,
		memory.NewSource("after-close", map[string]any{
			"after_close": map[string]any{"value": "unexpected"},
		}),
	))
	require.True(t, manager.Section("after_close").Empty())
}

func TestStopLeavesInjectedConfigManagerOpen(t *testing.T) {
	manager := config.NewManager()
	app := newTestApp(t, "external-config-manager", WithConfigManager(manager))
	require.NoError(t, app.initializeLocked(context.Background()))
	require.False(t, app.opts.configManagerOwned)
	require.NoError(t, app.Stop(context.Background()))

	require.NoError(t, manager.LoadLayer(
		"after-stop",
		config.PriorityOverride,
		memory.NewSource("after-stop", map[string]any{
			"after_stop": map[string]any{"value": "visible"},
		}),
	))
	var payload struct {
		Value string `mapstructure:"value"`
	}
	require.NoError(t, manager.Section("after_stop").Decode(&payload))
	require.Equal(t, "visible", payload.Value)
}

func TestConfigWatchKeepsServingChangesUntilRunning(t *testing.T) {
	configData := assemblyTestConfig(false)
	configData["test"] = map[string]any{"value": "initial"}
	mod := &recordingReloadModule{
		name:   "recording.reload",
		values: make(chan string, 1),
	}
	app, manager := newInitializedAppWithConfig(
		t,
		"config-watch-serving",
		configData,
		WithModules(mod, testTransportModule{recorder: newTransportRecorder()}),
		WithPlanOverrides(yassembly.EnableModule(mod.Name())),
	)
	t.Cleanup(func() { _ = app.Stop(context.Background()) })

	app.mu.Lock()
	app.state = lifecycleStateServing
	app.installConfigWatchLocked()
	app.mu.Unlock()

	require.NoError(t, manager.LoadLayer(
		"serving-change",
		config.PriorityOverride,
		memory.NewSource("serving-change", map[string]any{
			"test": map[string]any{"value": "updated"},
		}),
	))
	time.Sleep(50 * time.Millisecond)
	require.Zero(t, mod.count.Load())

	app.mu.Lock()
	app.state = lifecycleStateRunning
	app.mu.Unlock()
	app.wakeConfigWatch()

	require.Eventually(t, func() bool {
		return mod.count.Load() == 1
	}, 2*time.Second, 10*time.Millisecond)
	select {
	case value := <-mod.values:
		require.Equal(t, "updated", value)
	default:
		t.Fatal("reload did not observe the latest pending snapshot")
	}
}

func TestConfigWatchInvalidPayloadEntersDiagnostics(t *testing.T) {
	changes := make(chan source.Data, 1)
	cfgSource := &watchableAppConfigSource{
		mockConfigSource: &mockConfigSource{
			name: "watchable",
			data: minimalV3Config("grpc"),
		},
		changes: changes,
	}
	app := newInitializedApp(
		t,
		"config-watch-diagnostics",
		WithConfigSource("watchable", config.PriorityOverride, cfgSource),
	)
	t.Cleanup(func() { _ = app.Stop(context.Background()) })

	app.mu.Lock()
	app.state = lifecycleStateRunning
	app.installConfigWatchLocked()
	app.mu.Unlock()
	app.watchMu.Lock()
	stableGeneration := app.configGeneration
	app.watchMu.Unlock()

	stable := app.opts.configManager.Snapshot().Bytes()
	changes <- source.NewBytesData([]byte(`not-json`), json.Unmarshal)
	require.Eventually(t, func() bool {
		diag := app.assemblyDiagnostics()
		failure, exists := diag.SourceWatchFailures["watchable"]
		return exists && failure.State == config.SourceWatchFailed &&
			diag.LastErrorStage == "reload" && diag.LastError != nil &&
			strings.Contains(diag.LastError.Message, "config watch")
	}, 2*time.Second, 10*time.Millisecond)

	changes <- source.NewMapData(cfgSource.data)
	require.Eventually(t, func() bool {
		return len(app.assemblyDiagnostics().SourceWatchFailures) == 0
	}, 2*time.Second, 10*time.Millisecond)
	require.Equal(t, stable, app.opts.configManager.Snapshot().Bytes())
	app.watchMu.Lock()
	defer app.watchMu.Unlock()
	require.Equal(t, stableGeneration, app.configGeneration)
}

func TestSourceWatchDiagnosticsIndependentOfReload(t *testing.T) {
	first := &watchableAppConfigSource{
		mockConfigSource: &mockConfigSource{name: "first", data: minimalV3Config("grpc")},
		changes:          make(chan source.Data, 1),
	}
	second := &watchableAppConfigSource{
		mockConfigSource: &mockConfigSource{name: "second", data: map[string]any{}},
		changes:          make(chan source.Data, 1),
	}
	app := newInitializedApp(t, "config-watch-independent",
		WithConfigSource("first", config.PriorityRemote, first),
		WithConfigSource("second", config.PriorityRemote, second),
	)
	t.Cleanup(func() { _ = app.Stop(context.Background()) })
	app.mu.Lock()
	app.state = lifecycleStateRunning
	app.mu.Unlock()
	manager := app.opts.configManager
	waitForFailures := func(count int) {
		t.Helper()
		require.Eventually(t, func() bool {
			return len(manager.SourceWatchFailures()) == count
		}, 2*time.Second, 10*time.Millisecond)
	}
	cause := errors.New("raw parser details must remain private")
	bad := source.NewBytesData([]byte("invalid"), func([]byte, any) error { return cause })
	first.changes <- bad
	waitForFailures(1)
	second.changes <- bad
	waitForFailures(2)
	diag := app.assemblyDiagnostics()
	require.ErrorIs(t, diag.Errors.Reload, cause)
	require.Equal(t, "config:second", diag.Errors.Reload.Context["target"])
	encoded, err := json.Marshal(diag)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), cause.Error())

	load := func(data map[string]any) {
		t.Helper()
		require.NoError(t, manager.LoadLayer("reload-input", config.PriorityOverride,
			memory.NewSource("reload-input", data)))
	}
	load(map[string]any{"yggdrasil": false})
	reloadErr := app.Reload(t.Context())
	require.Error(t, reloadErr)
	second.changes <- source.NewMapData(second.data)
	waitForFailures(1)
	diag = app.assemblyDiagnostics()
	require.Contains(t, diag.SourceWatchFailures, "first")
	require.EqualError(t, diag.Errors.Reload, reloadErr.Error())
	require.EqualError(t, diag.LastError, reloadErr.Error())

	load(map[string]any{})
	require.NoError(t, app.Reload(t.Context()))
	diag = app.assemblyDiagnostics()
	require.Contains(t, diag.SourceWatchFailures, "first")
	require.ErrorIs(t, diag.Errors.Reload, cause)
	first.changes <- source.NewMapData(first.data)
	waitForFailures(0)
	diag = app.assemblyDiagnostics()
	require.Nil(t, diag.Errors.Reload)
	require.Nil(t, diag.LastError)
}

func TestValidateStartup_DoesNotFailForRuntimeResolvedBindings(t *testing.T) {
	tests := []struct {
		name      string
		configure func(*configtest.T)
	}{
		{
			name: "strict missing tracer builder",
			configure: func(ct *configtest.T) {
				ct.Set("yggdrasil.admin.validation.strict", true)
				ct.Set("yggdrasil.observability.telemetry.tracer", "missing-tracer")
			},
		},
		{
			name: "non-strict missing tracer builder",
			configure: func(ct *configtest.T) {
				ct.Set("yggdrasil.admin.validation.enable", true)
				ct.Set("yggdrasil.admin.validation.strict", false)
				ct.Set("yggdrasil.observability.telemetry.tracer", "missing-tracer")
			},
		},
		{
			name: "strict missing stats handler builder",
			configure: func(ct *configtest.T) {
				ct.Set("yggdrasil.admin.validation.strict", true)
				ct.Set("yggdrasil.observability.stats.server", "missing-stats-handler")
			},
		},
		{
			name: "non-strict missing stats handler builder",
			configure: func(ct *configtest.T) {
				ct.Set("yggdrasil.admin.validation.enable", true)
				ct.Set("yggdrasil.admin.validation.strict", false)
				ct.Set("yggdrasil.observability.stats.client", "missing-stats-handler")
			},
		},
		{
			name: "strict missing rest marshaler builder",
			configure: func(ct *configtest.T) {
				ct.Set("yggdrasil.admin.validation.strict", true)
				ct.Set("yggdrasil.transports.http.rest.port", 0)
				ct.Set(
					"yggdrasil.transports.http.rest.marshaler.support",
					[]string{"nope"},
				)
			},
		},
		{
			name: "strict missing client interceptor global",
			configure: func(ct *configtest.T) {
				ct.Set("yggdrasil.admin.validation.strict", true)
				ct.Set("yggdrasil.clients.defaults.interceptors.unary", []string{"nope"})
			},
		},
		{
			name: "strict missing client interceptor by service",
			configure: func(ct *configtest.T) {
				ct.Set("yggdrasil.admin.validation.strict", true)
				ct.Set(
					"yggdrasil.clients.services.user.interceptors.unary",
					[]string{"nope"},
				)
			},
		},
		{
			name: "strict missing transport security provider",
			configure: func(ct *configtest.T) {
				ct.Set("yggdrasil.admin.validation.strict", true)
				ct.Set("yggdrasil.transports.grpc.server.security_profile", "custom")
				ct.Set("yggdrasil.transports.security.profiles.custom.type", "missing")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ct := configtest.New(t)
			tt.configure(ct)
			resolved, err := internalbootstrap.CompileSnapshot(ct.Manager().Snapshot())
			require.NoError(t, err)
			require.NoError(t, settings.Validate(resolved))
		})
	}
}

func TestValidateStartup_Strict_FailsOnInvalidTLSSecurityProfileConfig(t *testing.T) {
	ct := configtest.New(t)
	ct.Set("yggdrasil.admin.validation.strict", true)
	ct.Set("yggdrasil.transports.grpc.server.security_profile", "tls-server")
	ct.Set("yggdrasil.transports.security.profiles.tls-server.type", "tls")
	ct.Set(
		"yggdrasil.transports.security.profiles.tls-server.config.server.cert_file",
		"/tmp/missing-cert.pem",
	)
	ct.Set(
		"yggdrasil.transports.security.profiles.tls-server.config.server.key_file",
		"/tmp/missing-key.pem",
	)

	resolved, err := internalbootstrap.CompileSnapshot(ct.Manager().Snapshot())
	require.NoError(t, err)
	require.Error(t, settings.Validate(resolved))
}

func TestInitializeLocked_FailsWhenDefaultLoggerHandlerBuilderIsMissingAtRuntime(t *testing.T) {
	manager := newTestManager(t, map[string]any{
		"yggdrasil": map[string]any{
			"observability": map[string]any{
				"logging": map[string]any{
					"handlers": map[string]any{
						"default": map[string]any{
							"type":   "missing",
							"writer": "default",
						},
					},
					"writers": map[string]any{
						"default": map[string]any{"type": "console"},
					},
				},
			},
		},
	})
	app := newTestApp(t, "missing-logger-handler", WithConfigManager(manager))
	require.Error(t, app.initializeLocked(context.Background()))
}

func TestInitializeLocked_FailsWhenServerTransportProviderIsMissingAtRuntime(t *testing.T) {
	manager := newTestManager(t, map[string]any{
		"yggdrasil": map[string]any{
			"admin": map[string]any{
				"governor": map[string]any{"port": 0},
			},
			"server": map[string]any{
				"transports": []any{"missing-server"},
			},
		},
	})
	app := newTestApp(t, "missing-server-provider", WithConfigManager(manager))
	require.Error(t, app.initializeLocked(context.Background()))
}

// --- resolveIdentityLocked ---

func TestResolveIdentityLocked(t *testing.T) {
	t.Run("name already set", func(t *testing.T) {
		app := &App{
			name: "already-set",
			opts: &options{},
		}
		_, err := app.resolveIdentityLocked(settings.Resolved{})
		require.NoError(t, err)
		assert.Equal(t, "already-set", app.name)
	})

	t.Run("name is trimmed", func(t *testing.T) {
		app := &App{
			name: "  trimmed  ",
			opts: &options{},
		}
		_, err := app.resolveIdentityLocked(settings.Resolved{})
		require.NoError(t, err)
		assert.Equal(t, "trimmed", app.name)
	})

	t.Run("nil app returns error", func(t *testing.T) {
		var app *App
		_, err := app.resolveIdentityLocked(settings.Resolved{})
		require.Error(t, err)
	})

	t.Run("nil opts returns error", func(t *testing.T) {
		app := &App{}
		_, err := app.resolveIdentityLocked(settings.Resolved{})
		require.Error(t, err)
	})

	t.Run("missing name returns error", func(t *testing.T) {
		app := &App{opts: &options{}}
		_, err := app.resolveIdentityLocked(settings.Resolved{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "app name is required")
	})
}

func TestStartupPublishesAllSourcesOnce(t *testing.T) {
	withTestFlagSet(t)
	t.Setenv(configSourcesEnvName, "bootstrap:env")
	os.Args = append(os.Args, "--"+configSourcesFlagName+"=bootstrap:flag")
	path := filepath.Join(t.TempDir(), "main.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`main: true
yggdrasil:
  config:
    sources: [{kind: bootstrap, name: declared}]
`), 0o600))
	manager := config.NewManager()
	var closed int32
	var events []config.Snapshot
	manager.Watch(nil, func(s config.Snapshot) { events = append(events, s) })
	var order []string
	builder := func(
		ctx configchain.BuildContext,
		spec configchain.SourceSpec,
	) (source.Source, config.Priority, error) {
		require.Empty(t, manager.Snapshot().Map())
		for _, key := range order {
			require.Equal(t, true, ctx.Snapshot.Section(key).Value())
		}
		if spec.Name == "declared" {
			require.Equal(t, true, ctx.Snapshot.Section("main").Value())
		}
		order = append(order, spec.Name)
		return &mockConfigSource{
			name:       spec.Name,
			closeCount: &closed,
			data:       map[string]any{spec.Name: true},
		}, config.PriorityRemote, nil
	}
	app := newTestApp(
		t,
		"startup-order",
		WithConfigPath(path),
		WithConfigManager(manager),
		WithConfigSourceBuilder("bootstrap", builder),
		WithConfigSource(
			"option",
			config.PriorityOverride,
			&mockConfigSource{
				name:       "option",
				closeCount: &closed,
				data:       map[string]any{"option": true},
			},
		),
	)
	require.NoError(t, app.initializeLocked(t.Context()))
	require.Equal(t, []string{"env", "flag", "declared"}, order)
	require.Len(t, events, 2)
	for _, key := range []string{"env", "flag", "main", "declared", "option"} {
		require.Equal(t, true, events[1].Section(key).Value())
	}
	require.NoError(t, app.Stop(t.Context()))
	require.Equal(t, int32(4), atomic.LoadInt32(&closed))
	require.NoError(t, manager.Close())
	require.Equal(t, int32(4), atomic.LoadInt32(&closed))
}

func TestStartupFailurePreservesInjectedManager(t *testing.T) {
	for _, tc := range []struct{ name, body, reason string }{
		{"file", "bad: [", "yaml"},
		{"declaration", "yggdrasil: {config: {sources: [{kind: missing}]}}", "not supported"},
		{"shape", "server: {}", "legacy top-level key"},
		{"decode", "yggdrasil: {server: true}", "server"},
		{"plan", "yggdrasil: {mode: invalid}", "unsupported mode"},
		{"validation", `yggdrasil:
  admin: {validation: {strict: true}}
  transports:
    security:
      profiles:
        broken:
          type: tls
          config:
            server: {cert_file: /missing-test-cert, key_file: /missing-test-key}`, "profile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withTestFlagSet(t)
			t.Setenv(configSourcesEnvName, "candidate:bootstrap")
			path := filepath.Join(t.TempDir(), "main.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tc.body), 0o600))
			manager := config.NewManager()
			defer manager.Close()
			require.NoError(
				t,
				manager.LoadLayer(
					"original",
					config.PriorityDefaults,
					memory.NewSource("original", map[string]any{"original": true}),
				),
			)
			events := 0
			manager.Watch(nil, func(config.Snapshot) { events++ })
			var closed int32
			app := newTestApp(
				t,
				"startup-rollback",
				WithConfigPath(path),
				WithConfigManager(manager),
				WithConfigSourceBuilder(
					"candidate",
					func(
						configchain.BuildContext,
						configchain.SourceSpec,
					) (source.Source, config.Priority, error) {
						return &mockConfigSource{
							name:       "candidate",
							closeCount: &closed,
							data:       map[string]any{"candidate": true},
						}, config.PriorityRemote, nil
					},
				),
			)
			err := app.initializeLocked(t.Context())
			require.ErrorContains(t, err, tc.reason)
			require.Equal(t, 1, events)
			require.Equal(t, int32(1), atomic.LoadInt32(&closed))
			require.Equal(t, map[string]any{"original": true}, manager.Snapshot().Map())
			_, ok := app.Identity()
			require.False(t, ok)
		})
	}
}

func TestAppFileOverrideOption(t *testing.T) {
	withTestFlagSet(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "main.yaml")
	other := filepath.Join(dir, "other.yaml")
	require.NoError(t, os.WriteFile(other, []byte("port: 2"), 0o600))
	require.NoError(
		t,
		os.WriteFile(
			path,
			[]byte(
				"port: 1\nyggdrasil:\n  config:\n    allow_file_override: true\n"+
					"    sources:\n      - kind: file\n        config: {path: "+other+"}\n",
			),
			0o600,
		),
	)
	manager := config.NewManager()
	defer manager.Close()
	app := newTestApp(
		t,
		"explicit-false",
		WithConfigManager(manager),
		WithConfigPath(path),
		WithConfigFileOverride(false),
	)
	require.ErrorContains(t, app.initializeLocked(t.Context()), "config:port")
	require.Empty(t, manager.Snapshot().Map())
}
