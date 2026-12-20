# Config Layers Recipe

## 何时使用

当你只想演示配置分层、typed section、watchable source，而不想再维护一个完整 runnable app 时，用这个 recipe 即可。

## 核心模式

把文件和环境变量放在同一批次。第二个源失败时，不会留下只包含文件的中间快照。以下代码位于接收 `ctx` 并返回 `error` 的函数内。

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

同级文件可以分别提供 `app.server.host`、`app.server.port`。若两个文件都设置 `app.server.port`，默认拒绝加载。要恢复按首次插入顺序覆盖的行为，用 `config.NewManagerWithOptions(config.WithFileOverride(true))` 构造 Manager。使用 App 或 `chain.Loader.LoadFile` 时也可在主文件中设置 `yggdrasil.config.allow_file_override: true`。普通 `LoadLayer` 不读取该策略。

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

## Watchable Overlay

如果 source 自己支持 watch，可以直接把它作为高优先级 layer：

```go
overlay := file.NewSource("override.yaml", true)
if err := manager.LoadLayer("app:override", config.PriorityOverride, overlay); err != nil {
    return errors.Join(err, overlay.Close())
}
```

然后再订阅 typed section：

```go
cancel := config.Bind[AppConfig](manager, "app").Watch(func(next AppConfig, err error) {
    // apply new config
})
defer cancel()
```

## 相关示例

- [02-runtime-bundle](../02-runtime-bundle/README_zh_CN.md)
- [03-diagnostics-reload](../03-diagnostics-reload/README_zh_CN.md)
