# Changelog

## v0.3.0 — 2026-12-16 复制预算与事件 ACK 语义（breaking wire，分支 v1/replication-budget）

> 协议 **DRAFT v2**（`protocol.Version` 1→2）：快照超单包预算时分片发送，
> `EVENT_ACK` 从累计语义改为逐事件语义。wire 布局对既有消息保持不变，
> 但语义与新消息类型是破坏性变更——**v1 客户端不得与 v2 zone 协商**
> （握手按 Version 拒绝）。module 仍为 0.x：breaking 调整随 minor 发布。

### 修复（P0）

- **快照不再静默降级为空帧**：旧实现第 56 条实体起 `EncodeSnapshot` 超
  1200 B，actor 把 `Entities` 清 nil 后重发「成功」的 0-entity 快照——
  实测 55 条=1184 B 正常、56/63/64 条=84 B 空帧、65 条编码错误；64 人
  负载中所有客户端测量期只收到 0 条实体记录而 tick 指标照常。现在
  ≤55 条保持原 `MsgSnapshot` 字节；>55 条按记录原序切成
  `MsgSnapshotPart`（同 tick、同 own-state，每包 ≤55 条 ≤1200 B），
  完整发出才计入快照计数；编码失败计入 `snapshot_encode_errors` 且
  **绝不**用空帧替代。
- **乱序 ACK 不再删除未确认事件**：`EventAck.Seq` 原按「≤ seq 累计删除」
  加单调水位解释——UDP 下 seq2 先于 seq1 到达时，客户端按到达顺序回的
  ack2 会把仍在重传集合里的 seq1 永久删除。现改为**逐事件**：只移除被
  点名的 seq；重复/迟到/seq0/未生成过的 seq 一律 no-op；fanout 在 uint32
  绕回时跳过 seq0（保留给「未确认」）。

### 新增

- `protocol.MsgSnapshotPart`（0x14）+ `SnapshotPart` +
  `EncodeSnapshotPart`/`DecodeSnapshotPart`；`EventAck` 文档改为逐事件合同。
- `protocol.PartitionEntities`：确定性、保序分片（无需分片时返回 nil）。
- `protocol.SnapshotAssembler`：客户端重组器——按 `ServerTick` 收齐
  `[0,PartCount)` 才应用整帧、index 序拼接 + NetID 去重、重复片幂等、
  乱序容忍、陈旧片按有符号 tick 距离丢弃（绕回安全）、缺片帧在被更新帧
  取代/缓存满/超时（`SnapshotPartTimeoutTicks=6`）时淘汰并计数
  `MissingParts`，**永不半帧应用**。
- 预算常量与公式：`SnapshotFixedBytes=84`、`EntityRecordBytes=20`、
  `MaxSnapshotEntities=55`、`SnapshotPartMetaBytes=2`（未来 AEAD tag 先从
  `MaxDatagram` 扣除再除）。
- metrics：`snapshot_parts_sent`、`snapshot_frames_sharded`、
  `snapshot_encode_errors`。

### 测试

- codec 边界矩阵 0/31/55/56/63/64/65：wire bytes、分片重组还原、坏 meta
  拒绝；assembler 全语义（首屏收齐/乱序/重复/丢片/旧 tick 含绕回/超时缺片/
  超大集合不退化为空）。
- actor 集成：真实帧路径断言无「成功空快照」、无超 MTU datagram、每个
  分片帧收齐；AOI 实体进出可见集穿过 56 条记录的分片帧。
- ACK：乱序不删早到事件、重复幂等、丢失→重传→ack 后停转、seq 绕回。
- minimal-zone netsim（60 ms RTT、±30 ms 抖动、10% 丢、5% 重复、固定种子）：
  观察者 seq1..17 连续 exactly-once、`EventsDropped=0`、实测重排 2 次、
  重复到达 2 次。

### 迁移说明（v0.2.0 → v0.3.0）

- 客户端须升到 `Version=2` 并处理 `MsgSnapshotPart`（Eldmark Online 在其
  m6/movement-collision-audit 阶段跟进升级与解析）。
- 客户端 ack 规则：**每个收到的事件（含重传副本）都要回 ack**——
  Godot `GoZoneTransport` 已是该行为（逐 seq 回 ack + `_seen_event_seqs`
  去重）；只回最大 seq 的旧客户端在逐事件语义下会让更早事件卡在重传里。
- ≤55 实体的 `MsgSnapshot` 字节布局与 v1 完全一致；`SimVersion` 未变。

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
