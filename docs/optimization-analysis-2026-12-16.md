# Yggdrasil 复杂度与热路径分析

日期：2026-12-16。当前实现：`e3834e34afdda05a63853af157b3583422017f50`。
对照基线：`fccb2969bd358bf65d11b76ca2373bb0a1dc8f81`。
平台：Apple M3、darwin/arm64、Go 1.26.0。

## 结论摘要

本轮最高优先级是新加入的 outbound call 生命周期逻辑。相同 mock transport 基准下，
`ClientInvoke` 从基线的 123.5 ns/op、248 B/op、5 allocs/op 增至当前的
417.3 ns/op、864 B/op、18 allocs/op。五次样本的计时区间没有重叠，分配差异稳定；
这是可复现的框架固定成本变化，约为 3.38 倍时间、增加 616 B 和 13 次分配。
它不是网络 RPC 延迟，也不能直接换算成生产吞吐。

其余被比较的核心热路径没有出现可确认的分配回退：Picker 仍为零分配，服务端分派仍为
96 B/op、3 allocs/op，REST 空查询和标量查询的分配也与基线相同。OTel 与 REST 的计时
样本有明显机器噪声；这些差异不应归因于当前改动。已有优化报告的控制面数据仍显示，
装配和配置发布的成本已大幅下降，且它们不在每请求路径中。

## 基准方法与结果

当前实现源码在测量后提交为 `e3834e3`；干净基线从 `fccb296` 导出到临时目录。两边均使用
Go 1.26.0、同一台 M3、`GOWORK=off`，每个包串行运行：

```text
GOWORK=off go test <package> -run='^$' -bench='<pattern>' -benchmem -benchtime=300ms -count=5
```

各基准按包分开串行运行：client、client/balancer、server、REST gateway 和 OTel stats。
表中计时为五次样本中位数，括号内为最小至最大样本。分配数在五次样本中一致。

| 基准 | 当前：ns/op（范围） | B/op | allocs/op | 基线：ns/op（范围） | B/op | allocs/op |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| `ClientInvoke` | 417.3 (391.7–497.4) | 864 | 18 | 123.5 (111.1–215.9) | 248 | 5 |
| `PickerNext` | 2.048 (1.882–3.196) | 0 | 0 | 1.954 (1.894–2.393) | 0 | 0 |
| `ServerDispatch` | 67.99 (65.78–75.94) | 96 | 3 | 69.47 (67.25–95.16) | 96 | 3 |
| REST query：empty | 1.621 (1.604–1.727) | 0 | 0 | 1.805 (1.682–2.033) | 0 | 0 |
| REST query：scalar | 107.9 (106.9–122.2) | 32 | 2 | 127.6 (107.1–141.7) | 32 | 2 |
| `OTelRPC`：NoOp provider | 334.7 (223.9–419.2) | 304 | 7 | 207.6 (185.0–209.4) | 304 | 7 |
| `OTelRPCSDK`：SDK recording | 2321 (2267–2643) | 3904 | 28 | 2654 (2405–2998) | 3904 | 28 |

`OTelRPC` 和 REST 基准涉及的实现文件在两个提交间没有变化。相同代码在两轮运行中的计时
中位数仍有差别，证明当前运行环境的 ns/op 波动足以掩盖小幅变化。它们的分配数一致，
可用于确认分配没有变化，但计时结果不用于排序优化收益。

`ClientInvoke` 使用 mock remote client 和 mock stream；它隔离了 Yggdrasil client 调用包装，
没有真实 gRPC、序列化、网络或服务端处理。`ServerDispatch` 也是内存中的 mock stream。
因此，两项结果只说明框架路径本身的成本。

## 每请求路径分析

### 1. 客户端调用与 call 生命周期：最高优先级

当前 unary 路径先建立 stream metadata context，再通过 `call.Begin` 建立 logical call；每次
transport attempt 又通过 `call.BeginAttempt` 建立 attempt context。成功打开 stream 后，
`clientStream.watch` 对调用 context 和 client context 分别注册 `context.AfterFunc`；完成时还要
停止 watcher、分类 attempt 结果并报告 picker。对应实现见
[transport/runtime/client/invoke.go](../transport/runtime/client/invoke.go)。

这些工作相对 RPC 次数是 O(1)，相对 attempt 数是 O(R)，但固定分配对极短 RPC 很显眼。
`BeginAttempt` 和 `Finish` 会更新 logical 状态并获取该 call 私有的 mutex；扩展调用 `Decision`
或 `Outcome` 时也会获取 call 私有的锁。它们不会把不同请求全局串行化，但每个 attempt 会增加
固定同步操作。

本次基准测得的 +616 B/op、+13 allocs/op 是整条 client mock 路径的差值，不能精确拆给某个
context 或回调；代码中新增的 logical/attempt 状态、context 包装和取消 watcher 是首要候选。
长连接 stream 的 watcher 生命周期可能持续很久，unary 与 stream 应分别评估。

Unary/stream interceptor chain 在 client 构造时创建，每次调用仍需执行 K 个 interceptor，成本为
O(K)。已有三层空操作链基准约为 31.6–33.1 ns/op、client 48 B/op、server 64 B/op、2 allocs/op；
链深增加会线性增加调用成本。

建议先补一组分解基准，分别覆盖 unary 成功、显式取消、client 关闭、stream 成功、重试一次，
并对 `Begin`、`BeginAttempt`、`watch` 和 `Finish` 做单项与组合测量。随后用 parallel benchmark
和真实 in-memory gRPC loopback 验证吞吐与分位延迟；在确认生命周期语义后，再考虑减少无需的
context 节点或取消回调。验收需同时看取消/关闭时 pick 资源恰好释放一次，不能只按分配数优化。

### 2. Picker 与并发争用

内置 round-robin picker 的 `Next` 执行一次共享 `atomic.Uint64.Add` 和一次取模，时间与端点数
无关，结果对象预先放在切片中；单线程基准约 2 ns/op 且为零分配。`client.pickerSnap.Load`
也是 O(1) 原子读取。正常选址不扫描所有 endpoint，也不拿 balancer 状态锁。

这不能证明高并发下仍维持约 2 ns：一个 picker 的所有 goroutine 都会写同一个原子计数器，
缓存行争用可能成为吞吐上限。当前基准是单线程 `for b.N`，没有测此争用。应使用
`testing.B.RunParallel` 覆盖 1、2、8、32、64 个 worker，并让端点数分别为 1、8、64；同时
记录每 endpoint 分布，避免用牺牲 round-robin 公平性换吞吐而未量化语义差异。

endpoint 更新、连接状态聚合和 picker 重建按 endpoint 数 E 扫描，约 O(E)，但它们发生在
resolver/balancer 状态更新时。该成本不在 `Next` 请求路径中。不可用 picker 的等待分支会阻塞
在状态变化或调用取消上；应作为故障场景单独测量，不与 Ready 热路径混算。

### 3. 服务端分派

`handleStream` 优先按规范化 method 字符串查询只读 route map，平均 map 查找为 O(1)，哈希成本
随 method 字符串长度 L 增长。路由未命中时才拆分 service/method 并查 service、method 或
stream map，仍与注册服务总数无关，额外成本约为 O(L)。本轮 mock 基准为当前
67.99 ns/op、96 B/op、3 allocs/op；基线为 69.47 ns/op，分配相同，没有可见回退。

benchmark 包含 Start、handler 调用和 Finish，并非只测 map lookup。每请求的 3 次分配值得继续
用 CPU/heap profile 归属，但现有数据不足以判断是哪一层产生，也不足以说明它是端到端瓶颈。
真实请求中的 codec、HTTP/2、网络和业务 handler 未包含在此数值中。

### 4. REST query 参数

空 query 在读取 protobuf reflection 之前直接返回，本次为 1.621 ns/op、零分配。单个 scalar
字段在 warmed descriptor/path cache 下为 107.9 ns/op、32 B/op、2 allocs/op，与基线分配一致。

含 Q 个 query 项时，主要工作随 Q 线性增加；每个嵌套路径的解析工作还随路径长度/深度 D 增长，
冷路径约为 O(QD)，热路径保留字段写入本身并执行缓存查找。缓存以 descriptor 和原始路径为键，
全局最多 4096 项；未命中且无法完整解析的路径不缓存。高基数路径超过容量后仍正确处理，
但会重复解析；`sync.Map` 的冷写入和跨应用共享也是值得观察的争用点。

当前基准只覆盖空 query 和 `wrapperspb.StringValue` 的一个 scalar 字段，且循环会重复同一个
路径；它不代表 nested、repeated、map、FieldMask、排除字段或多 query 项的完整成本。下一步应
分别测试路径深度、query 数、缓存命中/溢出和并发冷启动，并用完整 REST loopback 加入 JSON
marshal/unmarshal 与 middleware 成本。

### 5. OTel 与 stats

stats handler chain 在事件上按 handler 数 H 线性遍历；零 handler 返回内置 NoOp，单 handler
直接返回该 handler，多 handler 才创建 chain。`rpchttp` 预先判断内置 NoOp 并跳过 stats 事件对象，
gRPC adapter 则不安装框架 stats bridge；client 仍安装 `peerStatusHandler` 来识别 upstream trailer。
自定义 handler 仍会执行，所以不能把 NoOp 优化套到任意 wrapper 上，也不能把它理解为 gRPC 完全
没有 stats callback。

OTel 每个 RPC 至少要做 method entry 查找、创建 span/context；每个 payload/end event 在启用时
还会更新计数、记录 metric 或向 recording span 写事件。method cache 上限为每 handler 4096 个条目；
热项经过 `RWMutex.RLock` 查找，首次方法会解析并建立属性视图，超过缓存上限的方法不会缓存，
会在后续请求重复解析。缓存内存大致随 `handler数 × min(唯一方法数, 4096)` 增长。

当前 `OTelRPC` NoOp provider fixture 为 304 B/op、7 allocs/op；SDK recording fixture 为
3904 B/op、28 allocs/op，约多 12.8 倍字节和 4 倍分配。SDK fixture 使用 AlwaysSample 和
ManualReader，不含 exporter、网络导出或批处理队列；它包含 span/metric SDK 工作，但不能当作
生产 exporter 的总开销。此前优化报告记录 OTel handler 初始化成本由 5114 ns、16152 B、
121 allocs 降至 685.9 ns、2208 B、29 allocs；标准热缓存请求约 187.8 ns、304 B、7 allocs。
这些启动数据与每请求成本应分开看。

后续 OTel 基准需要区分 NoOp、SDK 且不录制、SDK AlwaysSample、metrics 开关、事件开关、
method cache miss 和 4096 项溢出；再对同一个 handler 做 parallel benchmark，检查读锁、SDK
provider 和 exporter 是否成为共享争用点。当前样本的计时波动较大，优先看分配和 profile。

## 复杂度速查

以下为正常输入下的主要增长关系；哈希键长度、分配器、序列化和业务回调会增加实际常数。

| 路径 | 规模变量 | 主要增长关系 |
| --- | --- | --- |
| Client Invoke | interceptor 数 K、transport attempts R | O(K + R)；call 固定工作每请求 O(1) |
| 内置 round-robin pick | ready endpoint 数 E | O(1) 时间、0 分配；并发原子争用不体现在 Big-O |
| Server route hit | method 长度 L | O(L) 字符串哈希，平均 O(1) map 探测 |
| Server fallback | method 长度 L | O(L) 解析和有限次 map 探测 |
| stats chain | handler 数 H、事件数 F | O(HF) |
| REST query | query 项 Q、路径深度 D、排除路径数 X | 热路径约 O(QD + QXD)，冷路径另含字段解析 |
| Assembly/DAG | module V、dependency edge E、capability C | 线性遍历加确定性排序成本 |
| OTel method cache | handler H、唯一方法 U | 内存 O(H × min(U, 4096))；溢出项每次重新解析 |

REST 排除路径只在存在排除项时进入额外前缀比较；上表的 X 项是保守上界。每项具体实现及
微基准覆盖范围见前述章节。

## 控制面复杂度与已测规模

运行时 snapshot 通过 `atomic.Pointer.Load` 读取；配置在 client 构造时解析成 settings、resolver、
balancer、interceptor 等对象，`Invoke` 不会每次重新 decode 配置或重建 interceptor chain。
这使配置解析、模块能力收集和绝大多数注册表查找留在初始化/重载路径。

已有优化报告中的模块规划基准为：

| 模块数 | 规划时间 | B/op | allocs/op |
| ---: | ---: | ---: | ---: |
| 10 | 34.7 µs | 65,271 | 342 |
| 100 | 60.3 µs | 97,607 | 350 |
| 500 | 327.0 µs | 285,586 | 361 |

100 到 500 个模块时，输入规模增至 5 倍，规划时间约增至 5.42 倍，分配数仅从 350 增至
361。500 模块规划约 0.327 ms；Hub.Seal 的 500 模块旧测值为 141 µs、546,678 B、87 次分配。
这是启动/规划路径，不能与单 RPC 延迟直接比较。assembly 激活需要遍历模块和 capability，
为稳定输出还需排序；DAG 建立遍历模块和依赖边，并对 ready 层、依赖名做确定性排序。
适合跟踪模块数、capability 数、依赖边数三种规模，而不是只用模块数推断所有输入成本。

配置路径也已做过有价值的控制面优化：已有报告中 SnapshotDecode 为 2.72 µs、3696 B、
61 allocs；分层 Manager 发布为 58.1 µs、1327 B、19 allocs。配置快照发布/Decode 不属于
每请求热路径；若业务在 handler 内主动调用 `Snapshot.Value` 或 `Map`，其隔离克隆成本则由
该调用频率和配置树大小决定。

当前治理功能在 App 启动时遍历已配置 service 并排序，再对每个 service 查询 G 个 contributor，
复杂度约 O(S log S + SG)；创建单个 client 时为 O(G)。这些逻辑在启动、重载或 client 构造时运行，
不是 `Invoke` 每次执行的成本。治理状态端点会遍历 provider 并编码状态，属于低频诊断请求。

## 跨仓库集成观察

工作区的 `yggdrasil-ecosystem` 当前也有未提交改动，并使用 `rpc/call` 能力；这些观察不在上述
核心基准和提交对照里。`modules/xds/traffic/balancer_picker.go` 的 xDS picker 对同一 cluster
的 round-robin、least-request 等路径使用 per-cluster mutex；同时 `Next` 在选择期间持有 balancer
的共享读锁。`modules/xds/internal/resource/status.go` 的证据 ledger 在每次成功路由决策时获取
共享 mutex，并更新计数与时间戳。高并发下，这些锁可能比 Yggdrasil 内置 picker 更值得优先测量；
当前没有并发或端到端数据，不能断言它们已成为实际瓶颈。

建议在 ecosystem 单独测 endpoint 数 1/2/16/128、cluster 数和并发 worker，并分别启用/禁用
证据计数、outlier、breaker 和 rate limiter。报告该路径时，应把 extension 成本与 Yggdrasil
client wrapper 成本分开。

## 优先级与验证建议

1. **P1：解释 client invocation 的 +13 allocs、+616 B。** 拆测 call 生命周期的每个阶段；按 unary、
   stream、取消、重试分类。先建立每请求成本预算，再决定是否缩减 context/watcher 固定工作。
2. **P1：验证并发瓶颈。** 为内置 picker、OTel、stats chain 增加 parallel 性能夹具；用 CPU profile、
   mutex profile 和 block profile 观察共享 atomic、RWMutex、SDK 导出和取消回调。
3. **P2：补全端到端对照。** 用 in-memory gRPC 和 REST loopback，固定 payload、middleware、
   interceptor、stats 配置；记录 throughput、p50/p95/p99、B/op、allocs/op。再用真实网络压测
   验证传输与 exporter 成本。
4. **P2：测缓存基数边界。** REST path cache 与 OTel method cache 都要覆盖热命中、冷启动、容量上限、
   溢出和并发首次插入，并报告长期堆占用。
5. **P3：继续监控控制面扩展。** 规划基准将模块、capability、依赖边分别扩大，补测高 fan-out、
   长依赖链和大量配置 service 的治理校验；这些结果用于启动与重载 SLO。

## 结论边界

- 本报告没有改动 Go 源码或公开 API；新增文件仅为分析文档。
- 所有新跑基准均为 `go test -run='^$' -bench=... -benchmem`，没有运行单元测试套件。
- 短微基准只在本机 M3/Go 1.26.0 上执行，每项 5 个 300 ms 样本；不代表跨机器结果。
- 没有运行 race、真实网络负载、端到端尾延迟、CPU/heap/mutex profile 或生产 exporter。
- 规划和配置数据引用已有 `docs/optimization-report-2026-12-14.md` 中的记录，不是本次重新测量。
