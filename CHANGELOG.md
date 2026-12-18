# Changelog

## v0.5.1 — 2026-12-18 SPAWN 自标志逐会话标记（wire 语义补齐，分支 v1/identity-appdata）

> v0.5.0 只加了字段；本补丁让**框架在逐会话入队时**给"收件人自己的
> SPAWN"打上 `SpawnFlagSelf`（`enqueueEvent`：`ev.Target == s.EntityID`）。
> 广播游戏只产出身体、看不见收件人，会话实体只有框架知道——通用自标志、
> 零 Eldmark 规则。**wire 布局与 v0.5.0 相同**（flag 位从不置到置位），
> 版本仍为3；v0.5.0 客户端收到的只是"没有自标志"的旧行为。

### 修复/新增（M6-2A §1.6）

- **`SpawnFlagSelf` 实际置位**：`enqueueEvent` 对 `Kind=EventSpawn &&
  Target==s.EntityID` 的逐会话副本 `Flags |= SpawnFlagSelf`（pending
  重传沿用同一副本）。红灯证据
  `eldmark-online/test-results/m6-2a/spawn_self_flag_red.txt`
  （v0.5.0：`own spawn flags =0x0`）；绿灯
  `TestSpawnFlagSelfMarksTheRecipientsOwnSpawn`：两会话各自的副本，
  只有拥有者带自标志、对方不带。

## v0.5.0 — 2026-12-18 身份应用数据与 SPAWN 阵营/本人标志（breaking wire，分支 v1/identity-appdata）

> **wire 升级 DRAFT v2→v3**；新增**可选** `zone.Identity.AppData`
> （进程内字段，框架不解释内容，上限512B）。既有 `zone.Game` 实现零改动
> 即可编译运行（AppData/SPAWN 新字段均为零值发送）；**v2 客户端会被 v3
> Zone 拒绝**——同仓双侧同步升级，无已部署外部客户端（M6-2A §1.6 决策）。

### 新增（eldmark 身份链的三个框架缺口，红→绿）

- **`zone.Identity.AppData []byte`**：验证器已核实的额外数据从 verifier
  直通 `game.Join`——框架只搬运、零解释（切片把票据里的阵营放在这里）。
  `zone.MaxIdentityAppData =512`：超限在 AUTH 阶段以 `RejectBadTicket`
  拒绝（隔离测试：0 会话、`AuthRejected=1`、明确 reject 上线）。
- **SPAWN 事件新增 `Realm uint8` + `Flags uint8`**（`SpawnFlagSelf`
  bit0 = 本人实体）：客户端不再按显示名猜"哪条 SPAWN 是我"。**仅
  EventSpawn 分支编码**：实测 spawn wire 62B（新字段恰 +2B）、HIT 47B
  与 v2 完全一致，其余事件字节零变化。
- **`protocol.Version` 2→3**：header 版本字节与 `TestHeaderGolden`
  同步为 0x03；解码按 `Version` 拒绝不匹配方，`SimVersion` 不变。
- **`RejectRealm = 10`**（additive）：票据阵营不被本 Zone 接纳时的
  明确拒绝码（负载单字节、无布局变化；eldmark 验证器映射使用）。

### 决策与证据

- 本人阵营到达客户端**不改 Welcome**：客户端在收到自身 SPAWN
  （SpawnFlagSelf）时回填 `welcome.realm`（DR-008）——wire 增量只有
  SPAWN 的 2 字节；快照记录布局零变化，M6-1C 的1186/1452B 预算断言不受影响。
- 红灯证明（对 v0.4.0 `82e6ad7` 编译失败）与绿灯测试：
  `TestVerifiedAppDataReachesGameJoin`、`TestIdentityAppDataOverLimitIsRejected`、
  `TestSpawnEventCarriesRealmAndSelfFlag`（含字节预算）、`TestHeaderGolden`。

## v0.4.0 — 2026-12-17 逐事件 ACK 绕回修复与定向入场事件（API 新增，分支 fix/event-ack-wrap）

> **wire 无变更**（仍为协议 DRAFT v2）；新增**可选**公共接口
> `zone.JoinEvents`，属向后兼容的 API 扩展，按仓库规范以 minor 发布。
> 既有 `zone.Game` 实现无需任何改动即继续编译、运行。

### 修复（P0，M6-1C §3）

- **uint32 绕回后在途事件的 ACK 不再被拒**：`handleEventAck` 原有
  `ack.Seq > nextEventSeq` 守卫在绕回后失效——pending=`[4294967295,1]`、
  `nextEventSeq=1` 时，`ACK(4294967295)` 被判为「本会话从未生成过的序号」
  直接返回，旧事件留在重传集合里转满 `EventMaxSends` 后被丢弃
  （隔离测试实测 pending 仍为两条）。现以**当前会话 pending 精确匹配为
  唯一权威**：只移除被点名的 seq；seq0、未知序号、重复确认、已淘汰序号
  一律不改变集合与计数。序号的「生成顺序」仍由 `nextEventSeq` 保证，
  「确认」不再做任何顺序假设。

### 新增：`zone.JoinEvents` 可选能力（M6-1C §1.3）

- 迟加入名册**定向投递**：实现该接口后，actor 在 `Join` 成功后调用
  `JoinEvents(tick, who, entity)`，返回的事件**只发给加入者**——按该
  会话自己的序号入 pending，复用原有重传/逐事件 ACK/`EventsSent`/
  `EventsAcked` 路径，绝不广播给其他会话。
- 背景：名册事件走 `DrainEvents` 会广播给**所有人**——每次加入把全量
  旧实体 SPAWN 重发给每个会话（每份都单独重传直到各自被 ack），Eldmark
  实测55人加入波次产生286452条控制队列丢弃（ACK 被挤掉→重传风暴→
  tick p50=50ms、快照掉到10Hz）。框架只负责**目标与投递**；名册内容
  仍是游戏自己的规则（新玩家的 SPAWN 继续走 `DrainEvents` 广播，老玩家
  恰好看到新人一次）。
- 三层保证的边界（ARCHITECTURE §8 已写明）：**逐事件 ACK** 保证每个
  seq 恰好送达一次（与到达顺序无关）；**接收方去重**保证每个业务事件
  只应用一次；**业务顺序**只由生成顺序（seq 序）保证——到达顺序不保证，
  需要顺序的接收方按 seq 排序或容忍迟到事件。

### 测试

- `TestEventAckAcrossSeqWrapInFlight`：pending=`[MaxUint32,1]` 在途跨界
  用例（回绕前旧用例先确认旧序号，覆盖不到此场景）——修复前
  `pending=[4294967295,1], want [1]` 失败，修复后通过；重复 ack 不双计、
  未知序号不改集合。
- `TestJoinEventsTargetedDelivery`：双客户端有线端到端——加入者收齐
  2条名册+1条广播（seq1..3 连续，名册与广播共用会话序号）；老会话
  在新人加入后 distinct seq 只 +1（仅广播）；名册未 ack 会按
  `EventRetransmitTicks` 重传、ack 后停转；`EventsSent/EventsAcked`
  计数正确。修复前超时失败（名册根本不会投递）。
- 全量 `go test ./...`（含两个 example、64人复制压测）、`gofmt -l` 空、
  `go vet ./...` 通过；CI linux `-race` 见 `.github/workflows/ci.yml`。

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
