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
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	internalbootstrap "github.com/codesjoy/yggdrasil/v3/app/internal/bootstrap"
	internallifecycle "github.com/codesjoy/yggdrasil/v3/app/internal/lifecycle"
	yassembly "github.com/codesjoy/yggdrasil/v3/assembly"
	"github.com/codesjoy/yggdrasil/v3/config"
	configchain "github.com/codesjoy/yggdrasil/v3/config/chain"
	envsource "github.com/codesjoy/yggdrasil/v3/config/source/env"
	flagsource "github.com/codesjoy/yggdrasil/v3/config/source/flag"
	internalidentity "github.com/codesjoy/yggdrasil/v3/internal/identity"
	"github.com/codesjoy/yggdrasil/v3/internal/settings"
	"github.com/codesjoy/yggdrasil/v3/module"
)

const (
	configFlagName        = internalbootstrap.ConfigFlagName
	configSourcesEnvName  = internalbootstrap.ConfigSourcesEnvName
	configSourcesFlagName = internalbootstrap.ConfigSourcesFlagName
	defaultConfigPath     = internalbootstrap.DefaultConfigPath
)

// Resolve and validate the same immutable input that will be handed to the Hub.
// In particular, do not re-read the live manager after publication: a watchable
// source is free to deliver another update immediately after the commit.
func (a *App) loadStartupPlan(ctx context.Context, logger *slog.Logger) (*yassembly.Result, error) {
	opts := a.opts
	if opts.configManager == nil {
		if opts.processDefaults {
			opts.configManager = config.Default()
		} else {
			opts.configManager = config.NewManager()
			opts.configManagerOwned = true
		}
	}
	var snapshot config.Snapshot
	var kinds []string
	var identity internalidentity.Identity
	var plan *yassembly.Result
	var release func() error
	err := opts.configManager.LoadBatch(ctx, func(batch *config.Batch) error {
		var err error
		kinds, err = stageConfig(batch, opts, logger)
		if err != nil {
			return err
		}
		snapshot = batch.Snapshot()
		resolved, err := internalbootstrap.CompileSnapshot(snapshot)
		if err != nil {
			return err
		}
		identity, err = a.resolveIdentityLocked(resolved)
		if err != nil {
			return err
		}
		plan, err = yassembly.Plan(ctx, a.assemblyInput(resolved, snapshot, identity, kinds))
		if err != nil {
			return err
		}
		release = batch.ReleaseSources
		return settings.Validate(plan.EffectiveResolved)
	})
	if err != nil {
		return nil, err
	}
	a.identity = identity
	a.identityResolved = true
	a.stableInputSnapshot = snapshot
	opts.configSourceKinds = kinds
	opts.resolvedSettings = plan.EffectiveResolved
	if !opts.configManagerOwned {
		opts.releaseConfigSources = release
		opts.lifecycleOptions = append(
			opts.lifecycleOptions,
			internallifecycle.WithCleanup(
				"config_sources",
				func(context.Context) error { return release() },
			),
		)
	}
	return plan, nil
}

func stageConfig(batch *config.Batch, opts *options, logger *slog.Logger) ([]string, error) {
	if opts.configFileOverride != nil {
		if err := batch.SetFileOverride(*opts.configFileOverride); err != nil {
			return nil, err
		}
	}
	loader := configchain.NewLoaderWithLogger(configSourceRegistry(opts), logger)
	var kinds []string
	flagValue, _ := internalbootstrap.ParseNamedFlagArg(os.Args[1:], configSourcesFlagName)
	for _, input := range []struct{ value, scope, origin string }{
		{os.Getenv(configSourcesEnvName), "bootstrap-env", configSourcesEnvName},
		{flagValue, "bootstrap-flag", "--" + configSourcesFlagName},
	} {
		if strings.TrimSpace(input.value) == "" {
			continue
		}
		specs, err := configchain.ParseSourceSpecs(input.value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", input.origin, err)
		}
		result, err := loader.StageSources(batch, specs, input.scope)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", input.origin, err)
		}
		for _, kind := range result.Kinds {
			kinds = appendConfigSourceKind(kinds, kind)
		}
	}
	path, explicit := internalbootstrap.ResolveConfigPath(opts.configPath)
	file, err := loader.StageFile(batch, path, explicit)
	if err != nil {
		return nil, err
	}
	for _, kind := range file.Kinds {
		kinds = appendConfigSourceKind(kinds, kind)
	}
	for i, item := range opts.configSources {
		name := strings.TrimSpace(item.Name)
		if name == "" {
			name = fmt.Sprintf("option:%d", i)
		}
		if err := batch.LoadLayer(name, item.Priority, item.Source); err != nil {
			return nil, fmt.Errorf("option config source[%d]: %w", i, err)
		}
		kinds = appendConfigSourceKind(kinds, item.Source.Kind())
	}
	if len(file.Sources) == 0 && len(kinds) == 0 && len(opts.configSources) == 0 {
		if err := loadDefaultConfigSources(batch, logger); err != nil {
			return nil, err
		}
	}
	return kinds, nil
}

func configSourceRegistry(opts *options) *configchain.Registry {
	registry := configchain.NewRegistry()
	if opts == nil {
		return registry
	}
	for _, mod := range opts.modules {
		provider, ok := mod.(module.ConfigSourceProvider)
		if !ok {
			continue
		}
		for kind, builder := range provider.ConfigSourceBuilders() {
			registry.RegisterContext(kind, builder)
		}
	}
	for kind, builder := range opts.configBuilders {
		registry.RegisterContext(kind, builder)
	}
	return registry
}

func loadDefaultConfigSources(batch *config.Batch, logger *slog.Logger) error {
	logger.Info(
		"loading default config sources",
		slog.String("env_prefix", "YGGDRASIL"),
	)
	envSrc := envsource.NewSource(
		[]string{"YGGDRASIL"},
		nil,
		envsource.WithName("default_env"),
		envsource.WithParseArray(","),
	)
	if err := batch.LoadLayer("config:env:default", config.PriorityEnv, envSrc); err != nil {
		return fmt.Errorf("default env config: %w", err)
	}
	flagSrc := flagsource.NewSourceWithOptions(
		nil,
		flagsource.WithIgnoredNames(configFlagName, configSourcesFlagName),
	)
	return batch.LoadLayer("config:flag:default", config.PriorityFlag, flagSrc)
}

func recordDirectConfigSourceKind(opts *options, kind string) {
	if opts == nil {
		return
	}
	opts.directSourceKinds = appendConfigSourceKind(opts.directSourceKinds, kind)
}

func appendConfigSourceKind(current []string, kind string) []string {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "" {
		return current
	}
	for _, item := range current {
		if item == kind {
			return current
		}
	}
	return append(current, kind)
}

func closeManagedConfig(opts *options) error {
	if opts.configManagerOwned && opts.configManager != nil {
		return opts.configManager.Close()
	}
	if opts.releaseConfigSources != nil {
		return opts.releaseConfigSources()
	}
	return nil
}

func (a *App) resolveIdentityLocked(resolved settings.Resolved) (internalidentity.Identity, error) {
	if a == nil || a.opts == nil {
		return internalidentity.Identity{}, errors.New("app options are not initialized")
	}
	a.name = strings.TrimSpace(a.name)
	if a.name == "" {
		return internalidentity.Identity{}, errors.New("app name is required")
	}
	return internalidentity.FromInstanceConfig(a.name, resolved.Admin.Application), nil
}

type sourceWatchFailureDiag struct {
	State config.SourceWatchState `json:"state"`
	Time  time.Time               `json:"time"`
	Error *yassembly.Error        `json:"error"`
}

// Watch failures are a diagnostic overlay, never records in the reload error slot.
func (a *App) addSourceWatchDiagnosticsLocked(diag *assemblyDiagnostics) {
	if a.opts == nil || a.opts.configManager == nil {
		return
	}
	failures := a.opts.configManager.SourceWatchFailures()
	var latest config.SourceWatchEvent
	var latestError *yassembly.Error
	for name, failure := range failures {
		reason := "source update failed"
		fix := "correct the source and wait for a valid update"
		if errors.Is(failure.Err, config.ErrSourceWatchStopped) {
			reason = "source watch stopped unexpectedly"
			fix = "replace the source or restart the application"
		}
		structured := yassembly.NewError(
			yassembly.ErrRuntimeReconcileFailed, "reload", "config watch: "+reason,
			failure.Err, map[string]string{
				"target": "config:" + name, "reason": reason, "fix": fix,
			},
		)
		if diag.SourceWatchFailures == nil {
			diag.SourceWatchFailures = make(map[string]sourceWatchFailureDiag, len(failures))
		}
		diag.SourceWatchFailures[name] = sourceWatchFailureDiag{
			State: failure.State, Time: failure.Time, Error: structured,
		}
		if latestError == nil || failure.Time.After(latest.Time) ||
			failure.Time.Equal(latest.Time) && name > latest.Layer {
			latest, latestError = failure, structured
		}
	}
	if diag.Errors.Reload == nil {
		diag.Errors.Reload = latestError
	}
	if diag.LastError == nil && latestError != nil {
		diag.LastError = latestError
		diag.LastErrorStage = "reload"
	}
}
