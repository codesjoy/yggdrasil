# Yggdrasil v3 优化实施与验证报告

日期：2026-12-14。起始提交：`ffc860f3edc81773b1af3bb75dcd7a78636a9412`。
本次修改保留在工作区，未创建提交。原始测试、性能数据和审查补丁位于忽略目录
`_output/optimization/`，不纳入源码提交。

## 1. 四组交付与审查入口

| 组 | 修改与效果 | 主要入口 |
| --- | --- | --- |
| 1：传输、RPC、生成器 | protobuf Marshal 直通；严格媒体类型快路径；空 Query 跳过；预编译头集合；四种链减少包装；只读路由索引；Picker 预构造结果；原子连接状态和默认调用选项；NoOp stats 桥接器省略；HTTP 地址发布及空闲连接关闭；REST 动态参数与服务局部计数修复；RPC stream 复用内嵌方法 | `transport/support/marshaler/`、`rpc/interceptor/`、`transport/runtime/`、`transport/protocol/`、`transport/gateway/rest/`、`cmd/`、`examples/protogen/` |
| 2：可观测性、发现 | 新增 metadata 覆盖合并；OTel 增量注入；stats 按配置代次缓存；builder 表并发保护；零/单 handler 快路径；每 handler 1024 方法缓存；标准状态码 RecordOption 缓存；非录制 span 跳过事件属性；trace ID 固定缓冲编码；registry/resolver 锁外构造、代次校验和失败候选清理 | `rpc/metadata/context.go`、`observability/stats/`、`observability/otel/`、`observability/logger/trace_handler.go`、`discovery/` |
| 3：配置、内部工具、Governor | 内部快照节点共享，保留调用方隔离；常见容器克隆快路径与统一引用追踪；env/flag 路径构建；插值快路径；watcher 忽略 Chmod 并支持替换和关闭；去重不改输入；Defer 锁外逆序执行；JSON 树脱敏与兼容回退；补丁事务；Content-Type 与固定摘要认证比较 | `config/`、`internal/configtree/`、`internal/settings/`、`internal/defers/`、`admin/governor/handle.go` |
| 4：装配、生命周期、重载 | Resolved 结构化克隆；capability Spec 单一来源；声明表归并默认项/链并复用显式选择；Diff 复用规范化；Hub 命名索引和结构化冲突归属；ConfigPath 比较复用；提前完成 App-local telemetry 绑定；资源复用/回滚所有权；一次候选 Snapshot 和提交前重启分类；runtime 原子发布；Stop 等待在途客户端构造 | `assembly/`、`module/`、`app/`、`yggdrasil.go`、中英文文档 05/06/08 |

四个审查补丁（含新增测试）及完整文件清单：

- `_output/optimization/01-transport.patch`
- `_output/optimization/02-observability.patch`
- `_output/optimization/03-config.patch`
- `_output/optimization/04-control-plane.patch`
- `_output/optimization/review-manifest.json`

补丁共同表示本次工作区差异，分组用于审查；最终门禁验证的是四组合并后的状态。

## 2. 兼容性决定与行为修复

- `JSONPb.Unmarshal` 保留首个 JSON 值、忽略后续内容和纯空白返回 `io.EOF` 的现有行为。
  本轮只实施 protobuf Marshal 直通。
- 导出 `Chain*` 的空链透传语义保留；运行时只在有效配置链为空时跳过构建。
  下游可以由重试拦截器重复调用，stream 空链路径可以正常工作。
- REST `UnaryServerInfo.FullMethod` 仍不带前导 `/`；RPC 分派保留带/不带 `/` 的兼容入口，
  malformed method、unknown service、unknown method 仍分开处理。
- `WithOutContext` 继续追加。新增 `OverrideOutContext(ctx, delta)` 对同名键进行隔离复制和替换，
  空增量返回原 Context；OTel 保留业务 metadata，只覆盖本次注入的 trace 字段。
- `Map`、`Value`、`Lookup` 和 Decode 的可变结果继续隔离复制；内部 Section/通知只共享不可变树。
  循环、重复引用、typed 容器、私有字段与大整数类型由同一克隆机制处理。
- 修复头名称大小写匹配、无版本强制模板被静默忽略和失败补丁残留。
  强制模板先执行已有代码/配置优先级，最终缺版本选择返回 `ErrTemplateVersionNotFound`。
- Capability 名称、模块名、ConfigPath、模板名/版本、公开错误码和诊断 JSON 形状保持稳定。
  Diff 的公开值继续采用 JSON 表示。
- 普通日志重载复用现有 telemetry provider/stats；内置 telemetry 选择或配置变更在提交前判定重启。
  exporter 参数热更新需要 provider 模块提供 staged reload。

## 3. 生命周期与资源所有权

| 资源/阶段 | 清理责任 |
| --- | --- |
| App 构造的 tracer/meter provider | App 保存 shutdown 回调；未变更重载复用时保留该所有权，成功替换才释放旧资源 |
| Prepare 失败或 Rollback | 关闭候选新资源；若已激活，先恢复旧 snapshot 和 shutdown 所有权 |
| Finalize | 只关闭被替换资源；Rollback 后 Finalize、重复调用均不再次释放 |
| Stop | 关闭客户端构造准入，等待已经准入的构造结束，再停止生命周期和关闭 App 持有资源 |
| 发现组件尚未发布的构造结果 | 构造失败或代次过期且实现 `io.Closer` 时，在全局锁外关闭 |
| 已返回给调用方的 Client | 保持调用方关闭责任；App 的构造屏障只保护创建过程 |
| 调用方提供的配置 Manager/Source | 保留已有 managed/borrowed 所有权选项，不因本次优化接管 |

重载只捕获一个候选配置 Snapshot，设置编译、规划和 Hub 使用同一值。
重启拒绝更新期望计划、错误及诊断，保留稳定计划、runtime 和活动资源；Manager 继续表达期望配置。
检测使用真实键名的完整树，覆盖 snake_case、大小写敏感服务名、业务路径与第三方模块路径。

## 4. 验证记录

以下命令已经执行；完整日志位于 `_output/optimization/`。

| 命令/检查 | 结果与证据 |
| --- | --- |
| `task doctor` | 准备阶段通过 |
| `GOCACHE="$PWD/.cache/go-build" INCLUDE_EXAMPLES=1 task fmt` | 通过；`format-delivery.txt` |
| `GOCACHE="$PWD/.cache/go-build" task check:strict` | 通过；`strict-complete.txt`，含 fmt、所有模块 lint/单元测试、覆盖率、tidy 和含 examples 的 race |
| 覆盖率门禁 | 根模块 85.6%；REST 生成器 87.6%；RPC 生成器 86.8%；门禁 80% |
| `GOCACHE="$PWD/.cache/go-build" task compat:grpc` | 通过；`compat-final.txt` |
| `task copyright:verify` | 通过；`copyright.txt` |
| 两个生成器 `GOWORK=off go build -o <repo>/bin/<plugin> .` | 从本次源码构建插件 |
| `PATH="$PWD/bin:$PATH" task proto:generate`（连续两次） | 通过；11 个 `*pb.go` 文件第二次 SHA256 全部一致，见 `generation-check.txt` |
| `GOCACHE="$PWD/.cache/go-build" GOWORK=off go test -race ./app -run "TestStopWaitsForClientConstructionBeforeClosingProviders|TestNewClientConcurrentWithStop" -count=3` | 通过；`client-construction-after.txt`。同一阻塞构造回归在修复前失败，见 `client-construction-before.txt` |
| `GOCACHE="$PWD/.cache/go-build" GOWORK=off go test ./assembly ./app ./internal/settings` | 声明表及选择缓存重构通过；`declarations.txt` |
| `git diff --check` | 通过 |

新增或已有回归覆盖：四种拦截器重试与空链、路由错误、Header/Trailer 和取消、自定义 codec、
metadata 覆盖与复制、stats/discovery 代次并发、OTel 缓存上限与非标准状态码、双 App 实际
HTTP/gRPC 请求的 SDK span/metric 隔离及日志重载后持续记录、配置 typed/循环/私有字段隔离、
watcher 替换与关闭、Governor 自定义 JSON/URL 脱敏及失败补丁、生成器复合参数与方法集合、
无 BusinessBundle 的提交前拒绝、候选回滚和资源只关闭一次。

## 5. 性能方法与结果

平台：Apple M3，darwin/arm64，`go version go1.25.7 darwin/arm64`，基准后缀 `-8`。
在停止严格测试负载后按包串行运行，前后均使用：

```text
go test <package> -run=^$ -bench=<pattern> -benchmem -benchtime=100ms -count=5
```

原始提交源码归档在 `_output/optimization/baseline-source/`。同一基准夹具复制到该归档，
仅为 SDK 测量补齐同版本测试依赖，生产实现保持起始提交内容。
原始结果为 `baseline-final.txt` 与 `after-final.txt`，环境为 `environment.json`，
每个实际命令及 cwd 记录在 `benchmark-commands.json`。表格采用五次采样的中位数；
不将短微基准的计时差异作为统计显著性或网络吞吐保证。

| 基准 | ns/op 前 → 后 | B/op 前 → 后 | allocs/op 前 → 后 |
| --- | ---: | ---: | ---: |
| `JSONPbMarshal` | 149.5 → 105.7 | 216 → 104 | 5 → 3 |
| `NormalizeContentType/application/json` | 63.68 → 1.612 | 48 → 0 | 1 → 0 |
| `NormalizeContentType/application/json;_charset=utf-8` | 152.7 → 3.815 | 336 → 0 | 2 → 0 |
| `NormalizeContentType/application/json;_broken` | 92.31 → 94.96 | 48 → 48 | 1 → 1 |
| `GetMarshaler` | 221.8 → 37.58 | 160 → 0 | 6 → 0 |
| `InterceptorChains/0/unary_client` | 1.941 → 1.958 | 0 → 0 | 0 → 0 |
| `InterceptorChains/0/stream_client` | 1.639 → 1.871 | 0 → 0 | 0 → 0 |
| `InterceptorChains/0/unary_server` | 1.736 → 1.658 | 0 → 0 | 0 → 0 |
| `InterceptorChains/0/stream_server` | 1.407 → 1.382 | 0 → 0 | 0 → 0 |
| `InterceptorChains/1/unary_client` | 2 → 1.929 | 0 → 0 | 0 → 0 |
| `InterceptorChains/1/stream_client` | 1.617 → 1.859 | 0 → 0 | 0 → 0 |
| `InterceptorChains/1/unary_server` | 1.657 → 1.658 | 0 → 0 | 0 → 0 |
| `InterceptorChains/1/stream_server` | 1.416 → 1.41 | 0 → 0 | 0 → 0 |
| `InterceptorChains/3/unary_client` | 47.48 → 33.08 | 72 → 48 | 3 → 2 |
| `InterceptorChains/3/stream_client` | 47.43 → 32.64 | 72 → 48 | 3 → 2 |
| `InterceptorChains/3/unary_server` | 45.11 → 33.06 | 96 → 64 | 3 → 2 |
| `InterceptorChains/3/stream_server` | 44.43 → 31.64 | 96 → 64 | 3 → 2 |
| `PickerNext` | 33.1 → 1.887 | 80 → 0 | 2 → 0 |
| `JSONHandlerInfo` | 292.8 → 294.2 | 0 → 0 | 0 → 0 |
| `JSONHandlerAnyScalars` | 431.4 → 429.1 | 0 → 0 | 0 → 0 |
| `JSONHandlerAnyObject` | 715.7 → 701.7 | 320 → 320 | 8 → 8 |
| `JSONHandlerGroupTwoLevels` | 694.5 → 703.1 | 448 → 448 | 8 → 8 |
| `TraceHandler/0` | 344.4 → 359.4 | 48 → 48 | 2 → 1 |
| `TraceHandler/3` | 473.2 → 486 | 48 → 48 | 2 → 1 |
| `TraceHandler/10` | 903.8 → 810.8 | 656 → 336 | 6 → 2 |
| `OTelRPC` | 1572 → 191.4 | 4784 → 304 | 43 → 7 |
| `OTelHandlerInit` | 541.2 → 5171 | 1224 → 16152 | 29 → 121 |
| `OTelRPCUncached` | 1661 → 1050 | 4784 → 2568 | 43 → 23 |
| `OTelRPCSDK` | 2968 → 1737 | 7264 → 3904 | 54 → 28 |
| `SnapshotDecode` | 13647 → 12548 | 5560 → 5128 | 113 → 86 |
| `NormalizeValue/scalar` | 1.596 → 1.053 | 0 → 0 | 0 → 0 |
| `NormalizeValue/nested-map` | 55538 → 30165 | 94497 → 81697 | 1215 → 415 |
| `NormalizeValue/typed-struct` | 870.2 → 678.3 | 1168 → 1024 | 20 → 14 |
| `PlanExplicitActivation` | 120742 → 98344 | 198885 → 215364 | 1159 → 1204 |
| `ClientInvoke` | 116.7 → 106.4 | 272 → 248 | 6 → 5 |
| `ServerDispatch` | 110.7 → 100.4 | 192 → 192 | 5 → 5 |
| `QueryParameters/empty` | 11.33 → 1.599 | 0 → 0 | 0 → 0 |
| `QueryParameters/scalar` | 151.3 → 144.3 | 64 → 64 | 4 → 4 |

可确认的局部结果：Picker 稳定 Next/Report 为 0 B/op、0 allocs/op；常见 MIME 与单值头协商为零分配；
四种三层拦截器链由 3 次分配减为 2 次；OTel 热缓存命中由 43 次分配减为 7 次；
空 Query 跳过反射且保持零分配。OTel 缓存命中后的事件复用 RecordOption，录制 SDK span 时仍有事件和 SDK 成本。

**需要保留的退化与取舍：**

- OTel 初始化（含首个方法）从 541.2 ns / 1224 B / 29 alloc 增为 5171 ns / 16152 B / 121 alloc。
  原因是预计算方法属性和 17 个标准状态码的记录选项。热路径收益来自提前付出这些成本；
  缓存有条目上限，但内存仍随实际方法名/属性和 handler 数量增长。容量外路径不预计算整组状态码。
- 100 个候选模块的规划由 120742 ns 降到 98344 ns，但 198885 B 增到 215364 B（约 +8.3%），
  1159 alloc 增到 1204 alloc（约 +3.9%）。结构化克隆保留类型与隔离正确性，本轮没有达成规划分配降低目标。
- trace logger 在 0/3 个业务属性时分配次数由 2 降到 1，但计时分别增加约 4.4%/2.7%；
  10 个业务属性由 656 B / 6 alloc 降到 336 B / 2 alloc，计时约降低 10.3%。
- 异常 MIME 和零/单拦截器等极短路径出现少量计时上升，字节与分配不变；表格完整保留这些结果。
  五次短采样不足以据此断言统计显著的吞吐变化。


## 6. 第二轮复杂度与性能优化

第二轮以第一轮工作区为基线，保留已有行为修复和优化，不重置工作树。实现重点是让常见 no-op、
空 metadata、REST query、OTel 缓存命中、配置快照发布和装配规划在规模扩大后仍保持有界成本。

### 6.1 实现改动

- `observability/stats` 增加只识别框架内置 marker 的 `IsNoOpHandler`；HTTP client/server
  在构造时计算 `emitStats`，no-op 请求不再调用 `TagRPC` 或创建 stats 事件对象。自定义 handler
  和包装后的 handler 仍按真实链执行。
- `rpc/metadata` 的四个空上下文读取返回 `nil, false`；有数据时仍复制隔离。新增空 metadata
  基准覆盖 in/out/header/trailer 四条路径。
- OTel handler 的 17 个标准状态码 `RecordOption` 按状态懒生成，每 handler 缓存上限提升到
  4096；缓存条目包含内联首方法和 `sync.Once` 状态槽，溢出、非标准状态码和 metrics 关闭
  走无缓存 fallback。
- REST query 参数改用无 `strings.Split` 的路径扫描；按“消息描述符 + 原始字段路径”缓存
  4096 项。命名、JSON name、嵌套消息、oneof、list/map、排除路径和未知字段语义保持不变。
- Assembly 的能力激活索引改为数字 ID 键、模块区间切片和按需 owner group；静态 mode、
  template 和声明路径注册表只构建一次。`Capabilities()` 仍在每轮规划最多调用一次。
- Config `Snapshot.Decode` 对已规范化的只读快照走 mapstructure 直接读取；需要目标隔离时
  才克隆源树。Manager 发布新快照时共享未变化的高优先级子树，旧快照保持不可变。

### 6.2 同环境性能数据

平台：Apple M3，darwin/arm64，`go version go1.26.0 darwin/arm64`。为消除工具链差异，
第一轮基线从 `ffc860f` 加第一轮四个审查补丁在 `/tmp` 重建，并与当前树使用相同的 Go 1.26
和同一命令：

```text
go test <package> -run=^$ -bench=<pattern> -benchmem -benchtime=300ms -count=5
```

原始输出保存在忽略目录 `_output/optimization/round2-baseline-*.txt` 和
`_output/optimization/round2-*.txt`。表中为五次采样的中位数。

| 基准 | ns/op 前 -> 后 | B/op 前 -> 后 | allocs/op 前 -> 后 |
| --- | ---: | ---: | ---: |
| `BenchmarkPlanExplicitActivation` | 133577 -> 61265 | 215532 -> 97601 | 1207 -> 350 |
| `BenchmarkOTelRPC` | 201.1 -> 187.8 | 304 -> 304 | 7 -> 7 |
| `BenchmarkOTelHandlerInit` | 5114 -> 685.9 | 16152 -> 2208 | 121 -> 29 |
| `BenchmarkSnapshotDecode` | 13068 -> 2723 | 5128 -> 3696 | 86 -> 61 |
| `BenchmarkManagerPublishLayeredConfig` | 165524 -> 58147 | 113776 -> 1327 | 1429 -> 19 |
| `BenchmarkQueryParameters/scalar` | 149.2 -> 107.2 | 64 -> 32 | 4 -> 2 |
| `BenchmarkHTTPClientStreamUnary/bytes=1024/recv` | 5921 -> 5616 | 9075 -> 8451 | 52 -> 44 |
| `BenchmarkEmptyMetadataAccess/in` | 18.83 -> 1.632 | 48 -> 0 | 1 -> 0 |
| `BenchmarkEmptyMetadataAccess/header` | 23.09 -> 6.144 | 48 -> 0 | 1 -> 0 |

相对同环境基线，`PlanExplicitActivation` 的 ns/B/alloc 分别下降 54.1%/54.7%/71.0%；
SnapshotDecode 为 79.2%/27.9%/29.1%；Manager 发布为 64.9%/98.8%/98.7%；REST scalar
为 28.2%/50.0%/50.0%；HTTP 1 KiB no-op 路径减少 8 次分配和 624 B/op。OTel 缓存命中
`RPC` 没有回退，HandlerInit 为 685.9 ns / 2208 B / 29 alloc。

OTel 缓存溢出 fallback（预热 4096 个方法后）为 1128 ns / 2584 B / 18 alloc；
`BenchmarkOTelRPCSDK` 仍从 1738 ns 上升到 2319 ns，B/op 和 allocs/op 保持 3904/28。
这是保留的取舍：按状态懒生成避免了初始化时预构造 17 份属性，SDK 录制路径仍有额外
fallback/记录成本；缓存命中 RPC 和 HandlerInit 均达到本轮门槛。

### 6.3 规划规模

| 模块数 | ns/op | B/op | allocs/op |
| ---: | ---: | ---: | ---: |
| 10 | 34668 | 65271 | 342 |
| 100 | 60334 | 97607 | 350 |
| 500 | 326962 | 285586 | 361 |

500/100 的 B/op 比为 2.93 倍，低于 5.5 倍门槛；500 模块绝对规划时间为 0.327 ms，
低于 10 ms。500 模块 `Hub.Seal` 基准为 141372 ns / 546678 B / 87 allocs，
用于防止后续把 DAG/能力索引退化回高分配路径。

### 6.4 未涉及路径回归

同一 Go 1.26 环境下，未涉及本轮热路径的 benchmark 逐项保持 B/op 和 allocs/op 不增；
代表值如下：

| 基准 | ns/op 前 -> 后 | B/op 前 -> 后 | allocs/op 前 -> 后 |
| --- | ---: | ---: | ---: |
| `BenchmarkJSONPbMarshal` | 102.5 -> 101.3 | 104 -> 104 | 3 -> 3 |
| `BenchmarkNormalizeContentType/application/json` | 1.632 -> 1.654 | 0 -> 0 | 0 -> 0 |
| `BenchmarkGetMarshaler` | 38.37 -> 38.97 | 0 -> 0 | 0 -> 0 |
| `BenchmarkPickerNext` | 1.890 -> 1.907 | 0 -> 0 | 0 -> 0 |
| `BenchmarkClientInvoke` | 105.7 -> 103.3 | 248 -> 248 | 5 -> 5 |
| `BenchmarkServerDispatch` | 113.0 -> 68.84 | 192 -> 96 | 5 -> 3 |

计时最大可见上偏约 1.6%，属于短采样噪声；其余字节和分配指标没有回退。`_output` 下的
原始日志保留了 JSON logger、拦截器、configtree 和 RPC 等完整回归样本。

### 6.5 验证

- `GOCACHE="$PWD/.cache/go-build" task check:strict`：通过；根模块覆盖率 85.6%，两个生成器
  分别为 87.6% 和 86.8%，含 examples 的 race 测试通过。
- `git diff --check`：通过。
- 第二轮 benchmark 使用 `-benchtime=300ms -count=5`；所有缓存和共享路径均有对应的并发、
  溢出、隔离或旧快照存活测试。
- 本机自动下载的 Go 1.26 toolchain 缺少 `covdata`；验证时在 `/tmp/ygg-go1.26` 用同一
  Go 源码补齐该工具，仅修复环境，不修改仓库或 Go 缓存。

## 7. 依赖及生成变更

根模块增加现有版本的 OTel SDK/metric SDK 直接测试依赖，用于实际 provider 隔离验证及 SDK 基准；
相应补齐 `uuid` 间接依赖和测试所需 checksum。
完整重新生成需要把 `codesjoy/reason/v1/reason.proto` 的 Go 映射指向
`github.com/codesjoy/pkg/proto/codesjoy/reason/v1`，examples/protogen 因而新增该注解模块，
版本为 `v0.0.0-20260812100337-f4b6f4ac7d17`；其依赖解析使 examples 相关的 googleapis/rpc
更新为 `v0.0.0-20260311181403-84a4fc48630c`。本次依赖变更用于测试和生成兼容，
没有引入新的运行时框架库。

`task proto:generate` 原来仅处理 error-handling 示例，本次改为按 `buf.gen.yaml` 完整生成，
覆盖 helloworld 和 library。普通 protobuf 文件按当前工具链重新生成的格式变化也包含在结果中；
没有手改生成代码。`stream_compat_test.go` 是手写测试，验证删除重复透传方法后内嵌方法集合兼容。

## 8. 保留边界

- JSONPb 完整 Unmarshal 直通、公开 metadata 零拷贝视图继续暂缓。
- OTel 每 handler 缓存 4096 个方法，首个方法内联保存；溢出后仍正常记录，缓存未命中与初始化成本单独计量。
- REST query 描述符缓存为进程级 4096 项，键为消息描述符和原始字段路径；未知或无效路径不缓存。
- Snapshot.Decode 只在目标类型或源树确实可能产生引用别名时克隆；NewSnapshot、Value、Map 仍返回隔离值。
- SDK 基准使用 AlwaysSample tracer 和内存 ManualReader，无 exporter、网络或批量队列。
  Invoke/dispatch 使用模拟 transport，不代表端到端 RPC 吞吐；本轮未测网络吞吐或生产尾延迟。
- 不承诺所有输入零分配；性能变化和退化都按实际结果记录。
- 每个 builder 可读取配置、注册表或触发重新配置；同一 builder 递归请求它自己正在构造的
  同名实例不属于支持的构造依赖，仍会等待自身完成。
- 本地 workspace、构建工具、缓存、原始性能结果与补丁输出均保持忽略，不进入源码提交。
