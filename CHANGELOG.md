# Changelog

## v0.2.0 — 2026-12-14 API 稳定化 + 最小 AOI（正式发布线）

> v0.1.0 是审计前的首个快照；本版本完成 P0/P1 之后的 API 收尾（Phase A）与
> 最小网格 AOI（Phase B），是 Eldmark Online 依赖的明确 tag（不再用本地
> replace）。仍属 0.x：1.0 前 minor 可能含破坏性调整，迁移说明随版本发布。
> wire 协议仍为 DRAFT v1（26 字节 header，双端黄金向量锁定）。

### 新增（全部为增量 API，既有使用者零改动）
- `zone.AdmissionVerifier`：合同 §7 命名；`zone.TicketVerifier` 保留为
  **弃用类型别名**（v1.0 移除），`Config.Verifier` 字段名不变。
- `zone.PersistenceHook` + `Config.Persistence`：会话起止通知
  （READY→OnSessionStart；真实 teardown→OnSessionEnd 恰一次、先于
  Game.Leave；nil 关闭；实现必须非阻塞）。
- `zone.ZoneAllocator` / `StaticAllocator`：控制面 Zone 分配接缝
  （v1 actor 不调用，见 architecture/DECISIONS.md DR-003）。
- `zone.NeutralInputPolicy` + `Config.NeutralInput`：静默 tick 的替代输入
  策略；`DefaultNeutralInput` 逐 tick 复刻原行为（≤6 tick 重复移动、其后
  清零、按钮保持），队列仍拥有 Tick 与 BtnSubstitut；nil=默认。
- `zone.GridAOI` + `PositionProvider`：方格 AOI 策略（cell 桶 + 视野方格
  精确判定；坐标由游戏侧注入，框架无世界知识，DR-004）；`AllVisible`
  默认与 `Filter` 签名不变。进入/离开可见集与 spawn/despawn 由 provider
  天然表达（无跨 tick 缓存；进入/离开事件通知属后续）。

### 工程与文档
- CI（`.github/workflows/ci.yml`）：Linux/Windows `go vet`+`go test`、
  两 example 独立步骤、Linux `-race`（本机无 C toolchain，race 由 CI 承担）、
  三平台交叉构建；`.gitattributes` 固定 LF。
- `architecture/DECISIONS.md`：DR-001 transport 取消语义=Close（合同 §6
  已同步修订，零代码变更）、DR-002 改名、DR-003 allocator 接缝、DR-004 AOI 形态。
- 测试新增：codec u32 序号/时间戳绕回黄金字节、scheduler 三项、
  auth/input 限速三项、UDP transport 三项、neutral policy 三项、
  Persistence/Allocator、GridAOI 四项（含 wire 字节与可见玩家数断言）。
- README：quickstart、扩展指南、协议与安全边界、CI 说明。

### 迁移说明（v0.1.0 → v0.2.0）
- 推荐改用 `zone.AdmissionVerifier`；`TicketVerifier` 别名可用到 v1.0。
- 其余均为增量：新 Config 字段全部可选（nil=原行为），无行为变化。

## v0.1.0 — 2026-12-14 首个带 tag 的 v1 快照（预1.0，API 仍可能按审计调整）

> 语义化版本自本 tag 起启用；1.0 前 minor 版本可能包含破坏性调整，
> 迁移说明会随版本发布。wire 协议仍为 DRAFT v1（26 字节 header，双端黄金向量锁定）。

### 运行时与生命周期
- `zone.Runner`：Start/Stop 幂等启停，关闭时唤醒 reader 并 join actor+reader
  goroutine，释放 UDP 端口；`Actor.Done` 覆盖正常停止与 fatal 错误。
- `zone.Manager`：多 Zone 注册表（StartZone/StopZone/StopAll/DrainZone）。
- graceful drain：draining 期间新 AUTH 得 RejectFull、READY 被拒（不留半创建
  session），等在区会话离开或超时后停止。v1 无 drain 通知消息（缺口已记录）。

### 可靠性与错误语义
- 控制队列双通道：AUTH/READY/LEAVE 关键队列优先排空，满载按类型计数并有
  定义回退（LoadingTimeout/静默超时/握手重传）；深队列不再虚增 drop 计数。
- adapter panic 边界：`safeStep` 恢复 → `AdapterPanics` 计数 + 带栈日志 +
  停止该 Zone（Runner 联动关停 reader/transport，进程存活）。
- 事件幂等：重复 EVENT_ACK 只计一次、DrainEvents 每事件只取一次（框架级测试）。

### 复制与观测
- `VisibilityPolicy`（默认 AllVisible）按 recipient 过滤快照；网格 AOI 为后续。
- `Report.SessionTraffic`：每客户端 bytes_in/bytes_out/inputs_accepted（每 tick
  快照，Auth 报文不计入）。

### Tick 与压测
- `SetTickWindow`/`ResetTickPercentiles`：窗口口径全量分位数（暖机/窗口/累计
  三层分离，零粒度样本单列）。
- 框架自带 `TestLoadTickRates`：30/60Hz 各10s（24 bot、3s 暖机），本机实测
  p99=1.11ms@30Hz / 1.07ms@60Hz，over-budget=0（单进程口径，不外推生产容量）。

### 示例
- `examples/minimal-zone`：移动圆点，UDP/扰动/握手幂等/压测。
- `examples/projectile-arena`（新增，第三个消费者）：服务器权威投射物竞技场，
  只用公共 zone.Game/Runner API；5 项单测 + 双 bot UDP 对战验收。
