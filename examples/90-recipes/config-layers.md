# Config Layers Recipe

## When to use

Use this recipe when you want to demonstrate configuration layers, typed sections, and watchable sources without maintaining a full runnable app.

## Core pattern

Load the file and environment in a single batch so a failed second source cannot leave a file-only snapshot. These snippets belong in a function accepting `ctx` and returning `error`.

```go
manager := config.NewManager()
defer manager.Close()

err := manager.LoadBatch(ctx, func(batch *config.Batch) error {
    if err := batch.LoadLayer("app:file", config.PriorityFile,
        file.NewSource("config.yaml", false)); err != nil {
        return err
    }
    return batch.LoadLayer("app:env", config.PriorityEnv,
        env.NewSource([]string{"APP"}, nil))
})
if err != nil {
    return err
}
```

Same-priority files may separately supply `app.server.host` and `app.server.port`. Defining `app.server.port` twice is now an error. To restore first-insertion-order overrides, construct the manager with `config.NewManagerWithOptions(config.WithFileOverride(true))`. An App or `chain.Loader.LoadFile` can instead read `yggdrasil.config.allow_file_override: true` from the main file. Plain `LoadLayer` never reads this policy from its data.

```go
type AppConfig struct {
    Server struct {
        Host string `mapstructure:"host"`
        Port int    `mapstructure:"port"`
    } `mapstructure:"server"`
}

var cfg AppConfig
if err := manager.Section("app").Decode(&cfg); err != nil {
    return err
}
```

## Watchable overlay

If the source supports watching, load it as a higher-priority layer:

```go
overlay := file.NewSource("override.yaml", true)
if err := manager.LoadLayer("app:override", config.PriorityOverride, overlay); err != nil {
    return errors.Join(err, overlay.Close())
}
```

Then subscribe to a typed section:

```go
cancel := config.Bind[AppConfig](manager, "app").Watch(func(next AppConfig, err error) {
    // apply new config
})
defer cancel()
```

## Related examples

- [02 Runtime Bundle](../02-runtime-bundle/README.md)
- [03 Diagnostics Reload](../03-diagnostics-reload/README.md)
