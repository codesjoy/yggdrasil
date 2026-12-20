---
status: Design Baseline
applies_to: Yggdrasil v3
document_type: architecture documentation
last_reviewed: TBD
---

# 05. Configuration, Declarative Assembly, and Hot Reload

> This document describes Yggdrasil's layered configuration model, declarative assembly planner, spec diffing, and staged hot reload semantics.

## 1. Layered Configuration Model

Yggdrasil uses immutable configuration snapshots. `Manager` owns multiple named layers, each with a priority. When any layer changes, the manager merges all layers, creates a new atomic snapshot, and notifies watchers only when their subscribed path actually changes.

Priorities from lowest to highest:

| Priority | Value | Source |
| --- | ---: | --- |
| `PriorityDefaults` | 0 | Hard-coded defaults |
| `PriorityFile` | 1 | YAML/JSON/TOML files |
| `PriorityRemote` | 2 | Remote configuration center |
| `PriorityEnv` | 3 | Environment variables |
| `PriorityFlag` | 4 | Command-line flags |
| `PriorityOverride` | 5 | Programmatic overrides |

Merge order: priority ascending, then insertion order ascending. Higher-priority values override lower-priority values; maps are deep-merged.

Equal-priority layers retain their **first insertion** order. A runtime `LoadLayer` with an existing name replaces the whole layer, not just the supplied fields. Arrays replace rather than append; `null` is an explicit value. A scalar replacing an object discards the old children, even if a later layer provides an object again. Removing a higher-priority field exposes the remaining lower-priority value.

**Migration: duplicate fields in same-priority files are now rejected by default.** This applies only to pairs with `Source.Kind() == "file"` at equal priority, including the main file. Shared parent objects are allowed; duplicate leaves (even equal values), arrays, `null`, and object/scalar collisions are errors. Different priorities and non-file overlays retain their previous ordering. File layer names must be unique within a startup batch.

If a later file intentionally overrides an earlier one, separate the duplicate fields or explicitly restore the previous behavior in the **main file**:

```yaml
yggdrasil:
  config:
    allow_file_override: true
    sources:
      - kind: file
        config: {path: ./server.yaml}
      - kind: file
        config: {path: ./local.yaml, watch: true}
```

`yggdrasil.WithConfigFileOverride(bool)` and `app.WithConfigFileOverride(bool)` take precedence over the main file, including explicit `false`. For a standalone manager use `config.NewManagerWithOptions(config.WithFileOverride(true))`. The policy is fixed at startup commit; other sources and hot updates cannot change it. Missing and unknown filename extensions fall back to YAML; an explicitly invalid `parser` is an error.

### 1.1 Source Loading

Configuration layers can come from explicit files, declarative sources, environment variables, flags, and programmatic overrides. File-based bootstrap starts from `WithConfigPath(...)` or the bootstrap config flag. If no config file, bootstrap source, or programmatic config source is loaded, the App installs default sources:

- an environment source with `YGGDRASIL` prefix, array parsing with `,`, and priority `PriorityEnv`;
- a command-line flag source with priority `PriorityFlag`.

Application identity is not part of the configuration tree. Pass it explicitly to `yggdrasil.Run(ctx, appName, ...)`, `yggdrasil.New(appName, ...)`, or `app.New(appName, ...)`.

### 1.2 Declarative Config Sources

Config sources can be declared in a config file under `yggdrasil.config.sources`, or during bootstrap with `YGGDRASIL_CONFIG_SOURCES` / `--yggdrasil-config-sources`. Bootstrap declarations are useful when the config file location or remote source itself must be discovered from env or flags.

Bootstrap source declarations accept:

- a JSON object: `{"kind":"env","priority":"env","config":{"prefixes":["APP"]}}`;
- a JSON array of source specs;
- a compact list: `env:APP:env,flag::flag`.

Built-in source kinds:

| Kind | Purpose | Notable config |
| --- | --- | --- |
| `file` | Load YAML/JSON/TOML config files | path and priority |
| `env` | Load environment variables | `prefixes`, `stripped_prefixes`, `parse_array`, `array_sep`, `ignored_vars` |
| `flag` | Load command-line flags | `ignored_names` |

The built-in env source ignores `YGGDRASIL_CONFIG_SOURCES` by default. The built-in flag source ignores bootstrap flags such as `yggdrasil-config` and `yggdrasil-config-sources` by default, so bootstrap controls do not leak into the application config snapshot.

Custom declarative sources can be registered with `WithConfigSourceBuilder(kind, builder)` or by modules implementing `module.ConfigSourceProvider`. Context-aware builders receive the snapshot loaded before the source is built, which lets a source use base config to locate credentials, endpoints, or namespaces.

### 1.3 Atomic startup and runtime updates

The App uses one `Manager.LoadBatch` for bootstrap declarations from the environment and then flags, the main file, its declared sources, programmatic sources, and default sources when applicable. Each builder sees the candidate snapshot containing earlier loads. The declaration list is expanded once after staging the main file, never recursively. Standalone `chain.Loader.LoadFile` uses its own batch; call `StageFile` to join an existing one.

Root shape checks, decoding, `settings.Compile`, pure assembly planning and validation of effective settings must succeed before commit. Changed configuration is published once. Failure, cancellation, a concurrent write or closure discards the batch and closes new sources in reverse order without replacing existing sources or watches. A missing optional default file is allowed; explicit files and declared sources are required. Hub initialization, business Compose, service startup and third-party builder side effects are outside this boundary.

At runtime each source updates independently; there is no multi-file transaction. `Watch` invokes the initial callback immediately and delivers updates synchronously outside the manager lock. A transition between missing and `null` notifies the exact path even though `Snapshot.Empty()` remains `true` in both cases. Success and error callbacks may call `Close()`: it prevents new commits and callback admissions without waiting for admitted user callbacks. The last snapshot remains readable.

## 2. Snapshot and View

A snapshot is immutable:

```go
type Snapshot struct { /* unexported */ }
```

Key methods:

| Method | Purpose |
| --- | --- |
| `Section(path ...string)` | Returns a sub-snapshot |
| `Decode(target any)` | Decodes into a struct |
| `Map()` | Returns a cloned map |
| `Bytes()` | Returns JSON encoding |
| `Empty()` | Reports whether the snapshot is empty |
| `Value()` | Returns a normalized clone |

A `View` is a scoped lens used by modules:

```go
type View interface {
    Path() string
    Decode(target any) error
    Sub(path string) View
    Exists() bool
}
```

When a module implements `Configurable`, the Hub automatically provides a scoped view for the declared path.

## 3. Declarative Assembly Planner

The planner is a pure function: it takes a configuration snapshot, module candidates, and overrides, then produces a deterministic result:

- active modules;
- capability defaults;
- chain selections;
- canonical spec;
- SHA-256 hash.

It does not instantiate runtime objects. The App layer consumes the planner result and registers modules in the Hub.

## 4. Planner Pipeline

```text
resolveMode
  -> resolveModules
  -> collectProviders
  -> resolveDefaults
  -> resolveChains
  -> buildEffectiveResolved
  -> compileCapabilityBindings
  -> validateBindings
```

### 4.1 resolveModules

- handles `DisableModule`;
- always includes required modules;
- includes auto modules when `AutoRule` matches;
- pulls modules owning explicitly selected capability providers;
- pulls modules owning explicitly loaded config-source kinds unless a direct
  builder satisfies the kind;
- includes `EnableModule` targets;
- rejects explicit activation of disabled modules;
- expands dependency closure.

### 4.2 resolveDefaults

Default selection order:

```text
code ForceDefault
  -> config force_defaults
  -> explicit config
  -> mode default
  -> module fallback score
  -> framework fallback
```

If no deterministic result exists and multiple providers are available, the planner returns `ErrAmbiguousDefault`.

### 4.3 resolveChains

A chain can be an explicit list or a template:

```yaml
yggdrasil:
  overrides:
    force_templates:
      rpc.interceptor.unary_server: default-observable@v1
```

After expansion, it is still an explicit ordered list validated through Hub `ResolveOrdered`.

## 5. Spec / Hash / Diff / Explain

```go
type Spec struct {
    Identity  IdentitySpec
    Mode      Mode
    Modules   []ModuleRef
    Defaults  map[string]string
    Chains    map[string]Chain
    Decisions []Decision
    Warnings  []Warning
    Conflicts []Conflict
}
```

- `Hash(spec)`: computes SHA-256 over canonical JSON.
- `Diff(oldSpec, newSpec)`: compares mode, modules, defaults, chains, and overrides.
- `Explain(spec)`: renders pretty JSON for diagnostics and dry-run.

## 6. Configuration Change Detection

Module-level reload detects changes by comparing JSON bytes for the module's config path:

```go
func configChanged(mod Module, oldSnap, newSnap config.Snapshot) bool {
    path := ""
    if item, ok := mod.(Configurable); ok { path = item.ConfigPath() }
    if path == "" { return false }
    parts := splitDotPath(path)
    return string(oldSnap.Section(parts...).Bytes()) != string(newSnap.Section(parts...).Bytes())
}
```

Only modules whose config path changed enter the reload set, unless `reloadAll` is requested.
The Hub reuses the comparison for modules sharing a `ConfigPath` within one reload.

Each App reload captures one candidate snapshot for settings compilation, planning,
and Hub reconciliation. Change detection compares the complete input tree using
its actual keys, including snake_case fields, case-sensitive service names,
business input paths, and third-party module paths. `Section` and watch delivery
share immutable nodes internally; `Value`, `Map`, `Lookup`, and `Decode` continue
to isolate caller-owned mutable values.

## 7. Staged Reload

Full reload path:

```text
Config Watch
  -> build new assembly.Spec
  -> diff old/new Spec
  -> classify restart-required or hot-reloadable
  -> Hub.Reload
  -> PrepareReload for affected modules
  -> Commit all prepared modules
  -> ReloadFinalizer after every commit succeeds
  -> publish stable snapshot after finalization
```

### 7.1 Prepare failure

- do not enter commit;
- roll back already-prepared modules in reverse order;
- enter degraded state if rollback fails.

### 7.2 Commit failure

- stop later commits;
- roll back the failing module and every previously committed module in reverse order;
- mark diverged / restart-required;
- restore the previous runtime adapter snapshot and close only unadopted adapters.

### 7.3 Rollback failure

- record failed module and failed stage;
- enter `ReloadPhaseDegraded`;
- expose status through governor / diagnostics;
- require external restart.

## 8. ReloadState

```go
type ReloadState struct {
    Phase           ReloadPhase
    RestartRequired bool
    Diverged        bool
    FailedModule    string
    FailedStage     ReloadFailedStage
    LastError       error
}
```

| Phase | Meaning |
| --- | --- |
| `idle` | Normal operation |
| `preparing` | Preparing reload |
| `committing` | Committing new state |
| `rollback` | Rolling back after failure |
| `degraded` | Cannot automatically recover; restart required |

Configuration watch uses one worker. The callback records the latest pending
snapshot and never invokes reload directly. Pending changes received while the
App is still `Serving` are applied when it enters `Running`. If another config
change arrives while a reload is building its plan, the worker reads the
manager's latest snapshot and keeps the newer generation pending.

`Manager.WatchWithError` reports source read, decode and file conflict failures without changing the
last successful snapshot. `Manager.WatchSourceEvents` reports `failed`, `recovered` and `stopped`
health transitions separately from snapshot changes, and `SourceWatchFailures` returns current
unresolved failures by layer. A valid update clears that layer's failure even when its content is
identical; no snapshot callback or App reload is generated for that recovery. Unexpected watch
stream closure is terminal and reported with `config.ErrSourceWatchStopped`; normal source
replacement and shutdown are silent. The App diagnostics expose unresolved failures under
`assembly.source_watch_failures`, without placing parse input or source errors in the HTTP response.
`errors.reload` and `last_error` only fall back to the most recent source failure when their
corresponding App error is absent. A successful reload does not clear unresolved source failures.

File sources watch the logical path's parent directory so atomic replacement, deletion and
recreation remain observable. Watch must be enabled for the source; the main startup file is not
watched automatically. Kubernetes projected volumes are detected through their `..data`
symlink, watched at the projection root, and checked every two seconds as a fallback for missed
filesystem events. `..data_tmp` and version-directory creation are ignored until `..data` switches.
This does not make Kubernetes `subPath` mounts updateable. An App-created manager is closed by the
App; an injected manager remains caller-owned, while the App still closes sources and watchers it
loaded.

## 9. Restart-Required Classification

The system should mark restart-required when:

- modules are added or removed;
- a capability default changes and cannot be switched smoothly;
- a non-reloadable module's config changes;
- `BusinessBundle` structure changes;
- service bindings change and require rebuilding the business graph;
- staged reload enters degraded state;
- the first reload implementation would need to re-run `Compose`.

Resolved settings and plan changes are classified before Hub prepare/commit,
even without a BusinessBundle. Rejection updates the desired plan and restart
diagnostics while leaving the stable plan, active runtime, and resources intact.
The Manager continues to represent the user's desired configuration.

Ordinary logging reloads reuse unchanged tracer/meter providers and stats handlers.
Exporter updates require a provider module with staged reload support; changes to
the built-in telemetry selection or configuration currently require a restart.
Candidate resources are closed on failed preparation or rollback. Successful
finalization closes only replaced resources; Stop retains shutdown ownership of
reused providers.

Restart-required is sticky until the process restarts. Diagnostics expose the
latest desired plan as `spec` with `current_spec_hash`, and expose the applied
plan separately as `last_stable_spec` with `last_stable_spec_hash`. The stable
applied plan remains the next diff baseline. Repeated reloads, including
reverting the configuration, continue to return `ErrReloadRequiresRestart`.

## 10. Configuration Example

```yaml
yggdrasil:
  mode: prod-grpc
  server:
    transports:
      - "grpc"
  transports:
    grpc:
      server:
        address: ":9090"
    http:
      rest:
        host: "0.0.0.0"
        port: 8080
  observability:
    logging:
      handlers:
        default:
          type: json
      writers:
        default:
          type: console
    telemetry:
      tracer: otel
      meter: otel
  discovery:
    registry:
      type: multi_registry
  extensions:
    interceptors:
      unary_server: default-observable@v1
  overrides:
    force_defaults:
      observability.logger.handler: json
    disable_modules:
      - observability.stats.otel
```

## 11. Operations Troubleshooting

- Check whether plan hash changed.
- Inspect Spec Diff: module/default/chain/config changes usually imply different actions.
- If restart-required is set, check for business graph changes or non-reloadable modules.
- If degraded, inspect failed module and failed stage.
- If `AmbiguousDefault` occurs, explicitly configure a provider or disable candidates.
- If `UnknownExplicitBinding` occurs, check whether the referenced module was
  registered and whether the provider name is correct.

## Default client interceptors

`yggdrasil.extensions.interceptors.unary_client` sets the default client chain. When overriding the chain per service, assign each quota to one consumer per stage. Modules subscribe to their own policy resources.
