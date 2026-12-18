# TickFire 决策记录（DECISIONS）

格式：背景（冲突来自哪份合同/代码）→ 决策 → 兼容方案 → 影响面。
与 IMPLEMENTATION_GAP.md 配套：GAP 记录"缺什么"，本文件记录"怎么定的"。

## DR-001 transport 的 context API（2026-12-14，resolved）

- 背景：架构合同 §6 要求 `ReadDatagram(ctx)`、`Send(ctx, addr, bytes)`；
  现行 `transport.Transport`（transport/transport.go）是无 ctx 的
  `ReadDatagram() / Send(to, data) / Close / Stats`。冲突登记于
  IMPLEMENTATION_GAP §2（P1-7），要求显式决策，不允许静默选边。
- 决策：**v0.x 保持无 ctx 接口，修订合同 §6 以描述现行接口**。理由：
  1. UDP 阻塞读的唯一可靠取消方式是关闭底层 socket；ctx 无法中断
     `ReadFromUDP` 系统调用，传 ctx 只会伪装可取消性（实现仍须 Close）。
  2. 关闭语义已被测试锁定：`Runner.Stop` 关闭 transport 唤醒 reader 并
     join 两个 goroutine（zone/runner_test.go），Close 就是 v1 的取消原语。
  3. v1 API 冻结前改签名会无谓破坏三个现有使用者。
- 兼容方案：零代码变更。合同 §6 文本在本仓库 docs/ARCHITECTURE_V1.md 与
  工作区根 TICKFIRE_ARCHITECTURE.md 同步修订；若 v1.0 出现真实的多调用方
  取消需求（如共享 transport 的多 goroutine 发送），按合同 §11 以 breaking
  变更引入 ctx 变体并附迁移说明。
- 影响面：transport 接口、ReadLoop、所有 Transport 实现与测试均不变。

## DR-002 AdmissionVerifier 命名（2026-12-14，resolved）

- 背景：合同 §7 命名 `AdmissionVerifier`，代码为 `zone.TicketVerifier`
  （语义一致、命名不同），GAP §1.10/§3 P2-18 要求决策。
- 决策：改名为 `AdmissionVerifier`，保留 `TicketVerifier` 为**类型别名**
  （`type TicketVerifier = AdmissionVerifier`）并标注 Deprecated，v1.0 移除。
- 兼容方案：别名使 eldmark 与既有测试零改动；`Config.Verifier` 字段名不变。
- 影响面：zone/game.go、zone/actor.go（字段类型）、README 术语。

## DR-003 ZoneAllocator 的接缝位置（2026-12-14，resolved）

- 背景：合同 §7 要求 runtime core 只依赖 AdmissionVerifier、Zone allocator、
  PersistenceHook 等接口；但 v1 拓扑是每 Zone 独立 socket（GAP §2 已决议），
  zone actor 内没有"把玩家分配到 Zone"的调用点——寻址属于控制面。
- 决策：在 `zone/hooks.go` 定义 `ZoneAllocator` 接口与 `StaticAllocator`
  （开发静态配置实现），**v1 不接入 actor 调用链**；接口供 launcher 与
  Nakama 控制面 adapter 使用，避免游戏侧各自发明。`PersistenceHook` 则
  实际接入 actor（handleReady/removeSession，nil 为无操作）。
- 兼容方案：纯新增，无破坏。
- 影响面：zone/hooks.go、zone/hooks_test.go、README 扩展指南。

## DR-004 AOI 网格的接口形态（2026-12-14，resolved）

- 背景：合同 §8 迭代顺序要求在 VisibilityPolicy 之后实现网格/区域 AOI；
  现行 `VisibilityPolicy.Filter` 只传 entity id（P1 定稿），网格判定需要
  坐标。两条路：a) 改签名为传 `[]EntityRecord`（破坏刚定稿的接口）；
  b) 由游戏侧注入 `PositionProvider`，策略通过回调取坐标。
- 决策：**b) —— `GridAOI` 实现 `VisibilityPolicy`，构造时注入
  `PositionProvider`（zone/aoi.go）**。理由：框架不携带世界知识（合同 §3
  依赖规则），坐标属于游戏状态、actor 不读实体位置；每次 Filter 重建
  cell 桶意味着没有共享可变网格状态——spawn/despawn 天然正确、无并发
  更新问题；P1 刚定稿的接口零破坏。
- 兼容方案：纯新增（`NewGridAOI` + `PositionProvider`），`AllVisible`
  默认与 Filter 签名不变；eldmark 与两个 example 零改动。
- 影响面：zone/aoi.go、zone/aoi_test.go、README、DEVELOPMENT_BLUEPRINT。
- 局限（随实现记录）：cell 桶每次 Filter 重建（O(candidates)），定位是
  实例房/小房间规模；大世界的持久化空间索引、进入/离开可见集的事件
  通知（spawn/despawn 消息化）属合同 §8 迭代顺序的后续步骤。

## DR-005 可靠事件 ACK 语义：逐事件而非累计（2026-12-16，resolved）

- 背景（M6-1B 审计 P0）：服务端按「`EventAck.Seq` ≤ n 全部确认」+ 单调
  水位解释 ACK，而 Godot 客户端按**各事件到达顺序**逐个回 ACK。UDP 乱序
  下 seq2 先于 seq1 到达时，ACK2 会把仍在重传集合中的 seq1 删除——且水位
  让迟到的 seq1 无法再进入待确认集合，可靠事件永久丢失。候选：a) 累计
  基线 + SACK 位图；b) 逐事件 ACK（只移除被点名的 seq）。
- 决策：**b) —— `EventAck.Seq` 恰好确认该 seq**（zone/actor.go
  `handleEventAck`）。重复/迟到/seq0/未生成过的 seq 一律 no-op，确认
  边界不存在故不可能回退；`Session.lastEventAck` 水位删除；fanout 在
  uint32 绕回时跳过 seq0（seq0 保留为「未确认」）。
- 理由：真实客户端（Godot `GoZoneTransport`）已经是逐 seq 回 ack +
  `_seen_event_seqs` 去重的实现——b 方案**零客户端改动**且与其行为一致；
  SACK 需要扩大 ack 载荷、引入基线/位图状态与回退规则，收益只在 ack
  合并上（事件本就低频）。丢失的 ACK 由「服务端重传 + 客户端对副本
  再 ack」恢复（minimal-zone netsim 实测）。
- 兼容方案：wire 布局不变但语义 breaking → `protocol.Version` 1→2；
  只回最大 seq 的旧客户端在新语义下会卡住更早事件，迁移说明见
  CHANGELOG v0.3.0；TickFire 内 load bot 改为逐到达回 ack。
- 影响面：zone/actor.go、zone/session.go、zone/event_ack_test.go、
  examples/minimal-zone（bot autoAck + netsim 事件测试）、协议文档 §6。
- 局限：每事件一个 ack 包（30 B 级）；不实现 ack 合并/SACK 窗口——
  事件低频（spawn/despawn/hit/death）下不构成带宽问题。

- 补遗（M6-1C，2026-12-17）：「未生成过的 seq 一律 no-op」的实现不能
  依赖 `ack.Seq > nextEventSeq` 的顺序判断——uint32 绕回后在途的旧 seq
  （pending=`[4294967295,1]`、`nextEventSeq=1`）会被误拒并转满重传上限
  后丢弃。**当前会话 pending 精确匹配是唯一权威**（zone/actor.go），
  回归用例 `TestEventAckAcrossSeqWrapInFlight`。

## DR-006 快照超预算：帧内确定性分片（2026-12-16，resolved）

- 背景（M6-1B 审计 P0）：`EncodeSnapshot` 单包上限 1200 B（84+20×n →
  55 条），第 56 条起 actor 把 `Entities` 清 nil 重发「成功」的 0-entity
  快照——64 人负载中所有客户端只收到 0 条记录而 tick 指标正常。候选：
  a) 增量/差量复制；b) AOI 过滤把记录压回预算内；c) 框架提供可组合的
  packet-budget 分片 API（帧内分片）。
- 决策：**c) 为主** —— `protocol.PartitionEntities`（确定性保序切块）+
  `MsgSnapshotPart`（同 tick/own-state 的分片帧）+ 客户端
  `SnapshotAssembler`（收齐整帧才应用）；actor 对 >55 条自动分片，
  不存在「删记录」路径。
- 理由：a) 需要基线/重同步协议与状态发散恢复，复杂度远超本阶段且与
  「逐帧可重建」要求相悖；b) 是正交优化（AOI 减少记录，但无法保证任何
  负载都 ≤55 条，且默认 AllVisible 时无效）——分片与 `VisibilityPolicy`
  组合使用（先 Filter 后 Partition）；c) 逐帧确定性、可单测、wire 合同
  清晰（§6），并且对 ≤55 条保持 v1 字节不变。
- 兼容方案：`protocol.Version` 1→2（新消息类型 + breaking）；Eldmark
  客户端在其 m6 阶段升级依赖并实现分片解析（本阶段不动其客户端协议）。
- 影响面：protocol/*、zone/actor.go、zone/metrics.go（parts/sharded/
  encode_errors 三计数）、测试矩阵、README/CHANGELOG/合同 §6 §8。
- 局限（POC 边界）：仍是全量快照（无差量压缩）；分片无独立可靠性
  （缺片由下一完整帧收敛 + `MissingParts` 计数，不做片级重传）；
  AEAD/加密未实现（预算公式已预留 tag 扣除位）；per-recipient
  enter/leave 事件通知与大规模多 Zone AOI 未实现。

## DR-007 迟加入名册：定向 JoinEvents 而非广播（2026-12-17，resolved）

- 背景（M6-1C §1.3）：`Game.Join` 里调 `AnnounceExisting` 把「已存在
  实体的 SPAWN」塞进公共 pending，`fanoutEvents` 广播给**所有**会话——
  每次加入把全量名册重发给每个人，每份都单独重传直到各自被 ack。A/B/C
  实测：Carol 加入时 Alice 的 SPAWN 在 A 名下出现第3个不同 seq；Eldmark
  55人加入波次286452条控制队列丢弃（ACK 被挤掉→重传风暴→tick p50
  50ms、快照10Hz）。候选：a) 游戏侧自行按接收者过滤（框架无此能力，
  不可行）；b) 新增可选 `zone.JoinEvents` 接口，actor 定向投递并复用
  现有可靠路径；c) 扩展 `DrainEvents` 为带目标的签名（改主接口，破坏
  所有实现）。
- 决策：**b)** —— 可选接口 `JoinEvents(tick, who, entity)`，Join 成功后
  调用一次，返回值只投递给加入者；序号、重传、ACK、指标与广播同路径
  （`enqueueEvent` 单一入口）。
- 理由：a) 框架没有目标概念，游戏无从表达；c) 破坏性改主接口且把
  「投递目标」混进本来无状态的 DrainEvents；b) 向后兼容（不实现=旧行为
  由游戏自己负责）、框架只做「目标与投递」这条通用能力、可独立测试
  （`TestJoinEventsTargetedDelivery`）。新玩家的 SPAWN 仍走广播——老会话
  恰好看到新人一次，加入者靠（net id, spawn tick）去重同 Tick 双份。
- 兼容方案：无 wire 可见变化；`zone.Game` 不变，新能力为独立接口 →
  SemVer minor（v0.4.0）。
- 影响面：zone/game.go、zone/actor.go（handleReady + enqueueEvent）、
  zone/join_events_test.go；Eldmark adapter 实现该接口并删除 Join 内的
  AnnounceExisting（其 e2e latejoin 测试钉住游戏侧不变量）。
- 局限：名册仍是全量（无差量/分页）；同 Tick 早于本加入的新人可能同时
  经名册与广播到达（接收方去重，emitSpawn 携带原始 spawn tick 即为此）；
  per-recipient AOI enter/leave 事件仍未实现。


## DR-008 本人阵营与身份标志的传递路径（2026-12-18，resolved）

- 背景（M6-2A §1.6/§4）：切片需要 (a) 验证器核实的阵营到达 `game.Join`
  （建实体的 side），(b) 客户端拿到本人与远端的真实阵营并区分"哪条
  SPAWN 是我"。候选：1) Welcome 携带阵营——框架在 AUTH 后构建 Welcome，
  要么让框架解释游戏语义、要么给 Identity 再加标量字段，且 Welcome 早于
  实体创建、拿不到游戏侧确认值；2) `Identity.AppData` 字节直通 Join +
  SPAWN 事件字段，客户端在**自身** SPAWN 到达时回填 `welcome.realm`；
  3) 游戏侧旁路（verifier→adapter 私有 map）——生命周期（拒绝/超时/
  重连）要游戏自己清理。
- 决策：**2)**。AppData（≤512B，框架只搬运）解决 Join 路径；
  `Event.Realm/Flags` 解决出生数据路径；`welcome.realm` 由客户端收到
  自身 SPAWN（`SpawnFlagSelf`）时回填——原版 `zone_sessions.gd:230` 也是
  把 realm 放进 welcome，本切片来源改为 Zone 确认的 SPAWN，语义等价且
  同时拿到远端阵营。wire 升 v3。
- 理由：1) 框架要解释游戏语义（或新增标量字段），时序上也拿不到确认值；
  3) 旁路状态无框架生命周期保证。2) 的两个载体都是"验证器已核实的数据"，
  框架零解释，字节预算已量化（SPAWN +2B，HIT 等非 SPAWN 事件零变化）。
- 代价：wire v3（同仓双侧同步升级、无外部旧客户端）；客户端要等自身
  SPAWN 才有 `welcome.realm`——现存消费点（门位预测、友伤预测、bot 视野）
  全部在 spawn 之后，回填时序安全（M6-2A 阶段一验收覆盖）。
