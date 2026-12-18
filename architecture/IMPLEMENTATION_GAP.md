# TickFire v1 实现差距清单（IMPLEMENTATION_GAP）

审计日期：2026-12-14　分支：`v1/framework-audit`（基线 `1890d76`，基于 main `38ab141`）
规范依据：`TICKFIRE_ARCHITECTURE.md`（与 `docs/ARCHITECTURE_V1.md` 内容一致，以下简称"架构合同"）、
`docs/DEVELOPMENT_BLUEPRINT.md`（以下简称"蓝图"）。

方法：逐条对照架构合同阅读当前代码与测试；证据来自本分支实测
（`go test -count=1 ./...` 21 项全绿，Go 1.23.2 windows/amd64；
`GOOS=linux/windows/darwin go build ./...` 全部通过）。
状态取值：**covered**（实现+测试证据齐全）/ **partial**（实现存在但测试或语义不完整）/
**missing**（未实现）/ **conflict**（代码与规范冲突，需决策，不允许静默选边）。
本轮只记录差距与修复任务，不重写框架。

## 0. P0 修复记录（2026-12-14，分支 v1/framework-audit）

四条 P0 全部完成并推送；下文 §1 表格保留审计时点的原始状态，以本节为准。

| P0 | 提交 | 代码文件 | 测试 |
|---|---|---|---|
| 1. 关闭/goroutine join | `d8dcabb` | `zone/runner.go`（新增 Runner：Start/Stop/join）、`examples/minimal-zone/main.go`（改用 Runner） | `zone/runner_test.go`：Stop 后 goroutine 回基线+端口可重绑、并发/重复 Stop 幂等、零流量阻塞 reader 时 Stop≤2s 返回 |
| 2. control 队列满载策略 | `34de8d8` | `zone/actor.go`（criticalCh 独立有界队列 AUTH/READY/LEAVE、每 tick 先排空 critical、pushControl 按类型计数+定义回退；删除“>75% 即计 drop”的误计）、`zone/metrics.go`（`ControlDropsCritical`） | `zone/control_queue_test.go`：按类型溢出计数、critical 不被普通积压饿死、READY 丢失→LoadingTimeout 兜底不产生半创建 InWorld、深队列不再虚增 drop |
| 3. adapter 错误边界 | `68225b0` | `zone/actor.go`（`safeStep` recover→`fatal zone error` 日志+栈、停止该 Zone tick 循环；`Done()` 信号）、`zone/metrics.go`（`AdapterPanics`）、`zone/runner.go`（watch Done→自动关停 reader/transport） | `zone/adapter_error_test.go`：panic 被恢复（进程存活）、AdapterPanics=1、goroutine 回基线、端口释放、Stop 仍可 join；Done 在正常 Stop 也关闭 |
| 4. Tick 顺序与事件幂等 | `55c9209` | 测试专用 `zone/fakes_test.go`（fake transport 注入/记录+fake game 计数） | `zone/actor_order_test.go`：每 tick 恰一次 Step、Join 先于同 tick Step、step<drain<event send≤snapshot send（pendingForce 同 tick 快照）、输入恰消费一次、静默客户端每 tick 仍得 neutral 输入、重复 EVENT_ACK 只计一次且 DrainEvents 不重发、重复 READY/LEAVE 不重复结算 |

**P0 门禁命令与结果（2026-12-14）**：

```bash
cd tickfire
gofmt -l <新增/修改文件>          # 无输出（工作区其余文件为 autocrlf CRLF，仓库内容 LF）
go vet ./...                      # 通过
go test -count=1 ./...            # 36 PASS / 0 FAIL（zone22、protocol7、netsim4、minimal-zone3）
GOOS=linux|windows|darwin GOARCH=amd64 go build ./...   # 三平台全部通过
# 兼容性：eldmark-online/go-zone-server go vet ./... && go build ./... 通过（P0 均为增量 API）
```

### P0 后剩余的实现缺口（状态更新）

- §1.1 Zone manager / 多 Zone runtime：**仍 missing** → P1（ZoneManager+graceful drain）。
- §1.2 关闭：**covered**（Runner）；scheduler 单测**仍缺** → P1。
- §1.3 队列：**covered**（按类型策略+回退+测试）；速率限制单测仍缺 → P1。
- §1.4 错误分类：**partial→基本 covered**：panic=fatal 已定义并测试；"输入拒绝/game data error" 走既有 metrics，但 Game 接口仍无 error 返回值（记录为已知设计：v1 以 panic 边界+metrics 分类，接口 error 化属 breaking 变更，列入 v1 API 稳定化评估）。
- §1.5 Tick 顺序：**covered**（fake 锁定）；neutral policy 仍为固定实现（接口化 → P2）。
- §1.6 事件：**covered**（重传有界由 eldmark e2e 佐证、ACK 幂等+单次 drain 由框架测试锁定）。
- §1.7 AOI、§1.8 per-client 字节、§1.9 负载30/60+CI+CHANGELOG、§1.10 allocator/PersistenceHook：**仍 missing/partial → P1/P2**。

## 0b. P1 实现记录（2026-12-14，分支 v1/p1-runtime 与 v1/projectile-example）

| P1 项 | 提交 | 代码文件 | 测试 |
|---|---|---|---|
| ZoneManager + graceful drain | `e27ddce` | `zone/manager.go`（StartZone/Zone/ZoneIDs/StopZone/StopAll/DrainZone）、`zone/actor.go`（draining：新 AUTH→RejectFull、drain 中 READY→拒绝建实体） | `zone/manager_test.go` 4 项：注册表启停/幂等、drain 拒新 join 并等现会话离开、超时强停、pending READY 不触发 Game.Join |
| VisibilityPolicy | `918b181` | `zone/visibility.go`（接口+AllVisible）、`zone/actor.go`（Config.Visibility + filterVisible 应用于快照） | `zone/visibility_test.go` 2 项：默认全量透传、自定义策略过滤并收到 recipient/候选 |
| per-client 网络统计 | `fe122e6` | `zone/session.go`（BytesIn/Out 原子计数）、`zone/actor.go`（reader 计入入向、sendTo/PONG 计入出向、每 tick 发布 SessionTraffic）、`zone/metrics.go`（Report.SessionTraffic） | `zone/traffic_test.go`：id/双向字节/接受输入数断言（实测 in=116B out=543B inputs=2） |
| 30/60Hz benchmark（框架自带） | `444ff55` | `examples/minimal-zone/load_test.go`（60Hz 输入+lead 看门狗、3s 暖机、SetTickWindow 全窗口分位数） | `TestLoadTickRates` 双速率子测试 + JSON 落 `test-results/load/minimal_{30,60}hz.json`。实测（24 bot×10s，本机）：**30Hz p50/p95/p99/max=511/928/1,111/1,111µs（样本58/300，零粒度242，over=0）**；**60Hz=519/666/1,074/1,074µs（样本70/600，零粒度530，over=0）**；快照精确 rate/2、批 30.0/60.8 每秒每客户端。零粒度占比高源于时钟粒度，分位数为 non-zero conditional 口径 |
| 第三个非 Eldmark 示例 | `f4ac769` | `examples/projectile-arena/{game,main,game_test,e2e_test}.go`（zone.Start/Runner 装配） | 5 项单元（join/leave 幂等、弹道单次结算、死亡/重生/击杀计数+精确重生 tick、TTL 过期无杂散事件、records 含投射物）+ `TestProjectileDuelOverUDP` 双 bot 真实 UDP 对战：恰10 笔 HIT、victim 血量恢复、快照可见运动中的投射物（5.2s PASS） |
| 公共 API 文档 | 本提交 | `README.md`（公共 API 与错误语义章节、三使用者、示例运行）、`docs/DEVELOPMENT_BLUEPRINT.md`（结构树与 B5 按现行代码修正） | — |

**P1 门禁命令与结果（2026-12-14）**：

```bash
cd tickfire
gofmt -l . + CR 不敏感 diff 校验      # 新增文件格式正确；其余为 autocrlf CRLF 差异
go vet ./...                          # 通过
go test -count=1 ./...                # 50 PASS / 0 FAIL（zone26、minimal-zone4、projectile9、protocol7、netsim4）
GOOS=linux|windows|darwin go build ./...  # 三平台通过
# 兼容：eldmark-online/go-zone-server go vet ./... && go build ./... 通过（全部为增量 API）
# benchmark：go test -run TestLoadTickRates -v ./examples/minimal-zone/
```

### §2 冲突表决议（已按「修正文档」落地）

| 冲突 | 决议 | 文档动作 |
|---|---|---|
| `transport/udp/` 子包 vs 单文件 | **保持单文件 `transport/transport.go`** | DEVELOPMENT_BLUEPRINT 目录树已改 |
| `simulation/`、`observability/` 包 | **保持并入 `zone/`**（Game 接口在 zone/game.go、metrics 在 zone/metrics.go） | 同上 |
| `testkit/bot/` | bot 留在各 example 内；抽通用 bot 仍是后续（P2） | 同上 |
| 蓝图 B5 接口名 vs 现行 `zone.Game` | **以 zone/game.go 为准**（三使用者在用） | B5 已加「现行接口为准」注记 |
| 合同 §6 `ReadDatagram(ctx)` vs 现无 ctx 接口 | **未决**——本阶段不改 API（避免破坏使用者）；v1 冻结前必须二选一（改合同 or ctx 化→major） | 保持 open，见 §3 P1-7 |
| 单 socket 多 Zone 路由 vs 每 Zone 独立 socket | **v1 = 每 Zone 独立 socket**（Manager 编排）；单 socket session router 列为后续 | 本文件与 README 已注明 |

### P1 后剩余缺口（更新）

- **仍 missing**：单 socket session router、drain 通知消息（协议无 NOTICE）、
  AOI 网格实现（接口已备）、CI（.github）、CHANGELOG/SemVer tag、`-race` 环境、
  neutral-input policy 接口化、TicketVerifier→AdmissionVerifier 改名、
  PersistenceHook/allocator 接口、codec 序号绕回测试、P2 各项（README 扩展章节已完成大半）。
- **scheduler/session速率/transport 的独立单测**（原 P1-9）仍缺：scheduler 有界追赶、
  输入200/s与 auth60/min 限速、UDP 收发关闭——目前由行为测试间接覆盖，列回 P2。

## 0c. Phase A API 收尾记录（2026-12-14，分支 v1/api-stabilize）

| 项 | 提交 | 代码文件 | 测试 |
|---|---|---|---|
| transport ctx 决策（P1-7） | `07af64b` | `architecture/DECISIONS.md`（新增，DR-001）、`docs/ARCHITECTURE_V1.md` §6 修订、根 TICKFIRE_ARCHITECTURE.md 同步、本文件 §2/P1-7 | 零代码变更；关闭语义证据=既有 `zone/runner_test.go` |
| AdmissionVerifier 命名（P2-18） | `b06ce12` | `zone/game.go`（改名 + 弃用别名 `TicketVerifier = AdmissionVerifier`）、`zone/actor.go`（Config 字段类型）、README 术语 | `zone/admission_test.go`：别名双向赋值编译锁定（v1.0 移除时一并删除） |
| PersistenceHook/allocator 最小接口（P2-19） | `4bfaa7b` | `zone/hooks.go`（两接口 + StaticAllocator）、`zone/actor.go`（`Config.Persistence` 接线：handleReady→OnSessionStart、removeSession→OnSessionEnd 于 Game.Leave 之前，nil 关闭） | `zone/hooks_test.go`：READY 起止通知各恰一次、未入区 session 不通知、重复 teardown 幂等、kick 路由带 reason；StaticAllocator 拒绝/显式 zone/哈希确定性 |
| neutral-input policy（P2-18） | `4880069` | `zone/input_queue.go`（`NeutralInputPolicy` + `DefaultNeutralInput` + `SetNeutralPolicy`；队列仍拥有 Tick 与 BtnSubstitut 两字段）、`zone/actor.go`（`Config.NeutralInput` → handleReady 安装） | `zone/neutral_policy_test.go` 3 项：默认边界（静默 ≤6 tick 重复移动、第 7 tick 清零、按钮保持、Tick 正确）、自定义策略收到 (last,tick,silent) 且 nil 恢复默认、Config→Step 端到端；既有静默行为测试不变 |
| codec 序号绕回（P2-14） | `745c3a0` | `protocol/codec_test.go` | `TestSequenceWraparoundRoundTrip`：header seq/ack/ackBits、input ticks、snapshot ServerTick/InputAckTick/ActionTick/RespawnTick、event/event-ack seq、welcome/pong tick @MaxUint32 + LE 黄金字节 |
| 层2 独立单测（P1-9） | `965de95` | `zone/scheduler_test.go`、`zone/rate_limit_test.go`、`transport/transport_test.go` | scheduler 3（准点、小超界单次追赶不重基、>3×interval 重基线+lag 统计）；限速 3（auth 60/min 预算+过限窗口重置、handleAuth 过限→RejectRateLimit+计数、输入批 200/s 上限恰 200 接受+1 拒绝）；transport 3（双向收发+统计、Close 唤醒阻塞读≤2s+幂等+关闭后 Send、非 UDP 地址 SendErrors） |
| CI + race（P2-11） | `1b5ccd6` | `.github/workflows/ci.yml`（ubuntu/windows test+gofmt+vet+两 example 独立步骤、linux race、三平台 build）、`.gitattributes`（text→LF） | CI run `49312704494` 全绿：test(ubuntu)✓、test(windows)✓、race(linux)✓ 1m01s、cross-build✓（本机无 C toolchain，race 只在 CI 跑） |

**Phase A 门禁命令与结果（2026-12-14）**：

```bash
cd tickfire
gofmt 内容检查（CR 不敏感 diff）            # 无真实差异
go vet ./...                                # 通过
go test -count=1 -v ./...                   # 68 PASS / 0 FAIL（--- PASS/--- FAIL 行计数：
                                            #   zone41、minimal-zone6、projectile-arena6、
                                            #   protocol8、netsim4、transport3）
GOOS=linux|windows|darwin go build ./...    # 三平台通过
# 兼容：eldmark-online/go-zone-server go vet ./... && go build ./... 通过（别名兼容，eldmark 零改动）
# CI：gh run 49312704494（push v1/api-stabilize）—— ubuntu+windows test、
#     linux -race（1m01s）、cross-build 全部通过
```

### §3 P2 状态更新（Phase A 后）

- ✅ 已关闭：P2-11（CI+race）、P2-14（序号绕回）、P2-18（verifier 命名 + neutral policy）、
  P2-19（PersistenceHook/allocator）、P1-7（transport ctx，DR-001）、P1-9（层2 单测）。
- P2-16 结构树/接口名文档修正：结构树与 B5 已随 P1 更新，本阶段补 hooks/DECISIONS/CI 行。
- 仍开放（发布阶段处理）：P2-12（CHANGELOG 增补、SemVer tag、eldmark `replace`→tag）、
  P2-15（README quickstart/扩展指南/非目标）、P2-17（buffer ownership/阻塞语义集中成文）。
- 其余仍开放：单 socket session router、drain NOTICE、网格 AOI（下一阶段）、
  `-race` 本机环境（已由 CI 承担）。

## 0d. Phase B AOI 网格记录（2026-12-14，分支 v1/aoi-grid）

| 项 | 提交 | 代码文件 | 测试 |
|---|---|---|---|
| 最小网格 AOI（合同 §8 迭代第 3 步） | `881329d` + 本节文档提交 | `zone/aoi.go`（`GridAOI` + `PositionProvider` + `NewGridAOI`：cell 桶 → 视野方格 cell 扫描 → 精确判定，每次 Filter 重建、无跨 tick 状态）、`zone/fakes_test.go`（fakeGame.records、fakeTransport.snapshotSizes） | `zone/aoi_test.go` 4 项：①进入/离开可见集（跨界往返）②spawn/despawn（范围内生成可见、消失即隐藏、超范围生成不显示）③可见玩家数（5 中 3 在范围内恰返回 3、recipient 消失→nil）④zone 集成：同一世界跑 AllVisible vs GridAOI——网格快照恰为 [90,91,92] 三条记录，**最大快照 144B < 全可见最小 204B**（3×20B 记录差；字节数与玩家数量都在真实 wire 上断言） |

**决策**：DR-004（architecture/DECISIONS.md）——`Filter` 保持 IDs-only，
坐标由游戏侧 `PositionProvider` 注入；`AllVisible` 默认与接口签名零破坏，
eldmark 与两个 example 零改动。局限已记录：实例房规模（每次重建桶）、
无进入/离开事件通知（合同 §8 后续步骤）。

**Phase B 门禁命令与结果（2026-12-14）**：

```bash
cd tickfire
gofmt 内容检查（CR 不敏感 diff）            # 无真实差异
go vet ./...                                # 通过
go test -count=1 -v ./...                   # 72 PASS / 0 FAIL（Phase A 的 68 + AOI 4）
GOOS=linux|windows|darwin go build ./...    # 三平台通过
# 兼容：eldmark-online/go-zone-server go vet ./... && go build ./... 通过（纯新增 API）
```

## 0e. Phase C 发布记录（2026-12-14，分支 v1/release-prep → main，tag v0.2.0）

| 项 | 提交/对象 | 内容 | 验证 |
|---|---|---|---|
| CHANGELOG + SemVer（P2-12） | `5539c4e` | `CHANGELOG.md` v0.2.0 条目：新增 API 清单 + v0.1.0→v0.2.0 迁移说明 + 0.x 声明；wire 兼容范围写入 README 协议节（Version/SimVersion 握手校验） | v0.1.0 已推送不改写；本版本对既有使用者零破坏（别名兼容）→ 按 SemVer 取 minor：**v0.2.0** |
| README quickstart/扩展指南/协议安全/阻塞语义（P2-15、P2-17） | `5539c4e` | `README.md`：Quickstart（CI badge、clone/test/run、`require github.com/tangfire/tickfire v0.2.0`）、扩展指南五步、协议与安全边界、buffer ownership 与阻塞语义、路线图更新 | 与 CI 步骤、示例命令一致 |
| Go module tag | `v0.2.0` → `5539c4e`（annotated，已推 origin） | 发布对象 = main tip（CI 绿后打 tag）；main 由 `8eb1232` ff 至 `5539c4e` | `git ls-remote --tags origin` 可见 v0.1.0、v0.2.0 |
| eldmark 迁移到明确 tag（P2-12） | eldmark `9984f07`（main） | `go-zone-server/go.mod`：`require github.com/tangfire/tickfire v0.2.0`、**删除本地 replace**、新增 `go.sum`；README/verifier 注释同步 `AdmissionVerifier` | `go list -m` → `v0.2.0`（无 replace）；`go vet`+`go build`+`go test -count=1 ./...` 对 tag 全绿（auth/game/e2e，e2e 45.8s） |

**Phase C 门禁命令与结果（2026-12-14）**：

```bash
# tickfire：release 分支 CI run 49317546484 全绿（ubuntu/windows test + 两 example
#   独立步骤、linux -race 1m01s、cross-build）；main push CI 49318158166 全绿。
# eldmark-online/go-zone-server（依赖 = tag v0.2.0）：
go list -m github.com/tangfire/tickfire    # github.com/tangfire/tickfire v0.2.0
go vet ./... && go build ./...             # 通过
go test -count=1 ./...                     # auth/game/e2e 全绿（e2e 45.8s）
```

**发布后仍开放的框架缺口（本阶段不处理）**：

- 单 socket 多 Zone session router（v1 = 每 Zone 独立 socket，Manager 编排）。
- drain 通知消息（协议无 NOTICE；drain 中客户端靠超时/重连感知）。
- AOI 后续：进入/离开可见集的 spawn/despawn 事件通知、持久化空间索引
  （GridAOI 每次 Filter 重建 cell 桶，定位为实例房规模）。
- `TicketVerifier` 弃用别名在 v1.0 移除；`zone.Game` 接口 error 化（breaking）待评估。
- 未来浮点字段的 NaN/Inf 守卫；eldmark 仓库自身的 CI；1.0 前不承诺 API 稳定。
- §3 状态：P2-12/15/17 ✅ 本阶段关闭；其余开放项见 §3 与各阶段记录。

## 0f. 复制预算与事件 ACK 记录（2026-12-16，分支 v1/replication-budget，tag v0.3.0）

审计来源：`M6-1B-MOVEMENT-AUDIT.md`（P0 两项：56 条实体后整帧降级为零；
累计 ACK 乱序删除未确认事件）。**本阶段只修 TickFire，eldmark 客户端协议
在其 m6/movement-collision-audit 阶段跟进**（v0.2.0 tag 与已推送历史不改写）。

| 项 | 提交 | 内容 | 验证 |
|---|---|---|---|
| 协议 v2 分片（P0-1 前半） | `4d1cce2` | `protocol.Version` 1→2；`MsgSnapshotPart`(0x14)+`SnapshotPart` codec；`PartitionEntities` 确定性分片；`SnapshotAssembler` 客户端重组（收齐整帧/乱序/重复/陈旧含绕回/超时缺片/NetID 去重）；预算常量 `SnapshotFixedBytes=84`、`MaxSnapshotEntities=55`、`SnapshotPartTimeoutTicks=6`；codec 边界矩阵 0/31/55/56/63/64/65 | `go test ./protocol/`：边界 wire bytes（84/704/1184 单帧；1186+106..286 分片）、坏 meta 拒绝、assembler 全语义 |
| actor 修复（P0-1 后半 + P0-2） | `2081894` | `sendSnapshot`：>55 条切 `MsgSnapshotPart`，编码失败计 `snapshot_encode_errors` 且**绝不发空帧**（删除「清 nil 重发」路径）；metrics 新增 `snapshot_parts_sent`/`snapshot_frames_sharded`/`snapshot_encode_errors`；`handleEventAck` 改逐事件语义（删 `lastEventAck` 水位），fanout 绕回跳 seq0；三套测试（actor 预算矩阵、ACK 乱序/丢失/绕回、AOI 进出可见集穿分片帧） | `go test ./zone/`：无「成功空快照」、无超 MTU datagram、分片帧逐 tick 收齐、乱序 ack 不删早到事件 |
| 事件丢包/重复/乱序 e2e | `bbffd1a` | minimal-zone bot `autoAck`（逐到达回 ack，含副本）+ `nextHeader` 加锁；`TestEventAckDeliveryUnderImpairment`（netsim 60ms RTT/±30ms 抖动/10% 丢/5% 重复，种子固定）观察者 seq1..17 exactly-once | 实测：contiguous 1..17、`EventsDropped=0`、客户端重排 2 次、重复到达 2 次、链路 in_drop=7/in_dup=4/out_drop=22/out_dup=6 |
| 文档与版本 | 本提交 | CHANGELOG v0.3.0（迁移说明：客户端须 v2 + 逐到达 ack）、README 协议/职责边界、合同 §6 快照预算与分片 wire 合同 + §8 正交性 + §11 版本史、DR-005/DR-006 | 与代码行为、测试名一致 |

**门禁命令与结果（2026-12-16）**：

```bash
gofmt -l .                 # 空（工作树 LF 规范化后）
go vet ./...               # 通过
go test -count=1 ./...      # protocol/zone/transport/netsim/examples 全绿
go test -race -count=1 ./... # 本机无 C toolchain（CGO 不可用）→ 由 CI
                             # linux race job 承担（同 v0.2.0 口径）
```

**本阶段后仍开放的框架缺口**：

- 片级可靠性：分片丢失不重传，靠下一完整帧收敛 + `MissingParts` 计数；
  无增量/差量复制、无 AEAD（预算公式已预留 tag 扣除位）。
- per-recipient AOI enter/leave 事件通知、持久化空间索引（合同 §8 后续）。
- 负载报告的「按客户端实体记录分布 / 收齐帧数 / wire bytes 分位数」
  在 64 人压测阶段（M6-1B 阶段 D）补全到 `TestLoadTickRates`。
- eldmark 客户端 v2 升级（依赖 tag + `MsgSnapshotPart` 解析 + Godot
  黄金向量换 v2）在 eldmark 仓库 m6 分支进行。
- §3 状态：P0 两项本阶段关闭；其余开放项见 §3 与各阶段记录。

## 0g. 身份链框架缺口记录（2026-12-18，分支 v1/identity-appdata，tag v0.5.0）

来源：M6-2A §1.6（eldmark `architecture/SOCIAL_MIGRATION.md` §5）。三个缺口
先以测试证明——对 v0.4.0（`82e6ad7`）**编译失败**，证据
`eldmark-online/test-results/m6-2a/tickfire_gap_red.txt`
（`unknown field AppData` / `unknown field Realm` / `undefined: SpawnFlagSelf`）
——再实现：

| 缺口 | 红（证明） | 实现 | 绿（测试） |
|---|---|---|---|
| 验证器的已验数据到不了 `game.Join` | `TestVerifiedAppDataReachesGameJoin` 无法编译（Identity 无处安放） | `Identity.AppData []byte` + `MaxIdentityAppData=512` + AUTH 超限 `RejectBadTicket` | auth→ready→Join 收到 `[2]`；超限=0会话/`AuthRejected=1`/明确 reject |
| SPAWN 事件无阵营与本人标志（客户端按显示名猜本人） | `TestSpawnEventCarriesRealmAndSelfFlag` 无法编译 | `Event.Realm/Flags` **仅 EventSpawn 分支**（+2B），`SpawnFlagSelf` | 往返 + 字节预算（spawn 62B、HIT 47B 与 v2 一致） |
| wire 版本需随布局升位 | — | `protocol.Version` 2→3，header 黄金 0x03 | `TestHeaderGolden` 绿；不匹配方按 `Version` 拒绝 |

**明确不改**：`Welcome` 不携带阵营（DR-008：客户端在自身 SPAWN 到达时回填
`welcome.realm`，wire 增量最小）；快照记录布局零变化（M6-1C 的1186/1452B
预算断言继续有效）；`SimVersion` 不变。

## 1. 逐项审计

### 1.1 Zone/transport 生命周期与组件边界（合同 §2、§3）

| 条目 | 状态 | 代码证据 | 测试证据 | 缺口 |
|---|---|---|---|---|
| 单进程多 Zone、每 Zone 单写者 actor | missing | 无 `zone/manager.go`、无 `runtime/` 装配层；`examples/minimal-zone/main.go` 与 eldmark `cmd/go-zone` 各自手工装配单 Zone | — | 缺 Zone manager（启动/停止/路由/容量）与 runtime launcher（合同 §2、蓝图 A） |
| 单写者纪律 | covered | `zone/actor.go`：sessions/entities 仅 actor 写；`session.go` 注释明确 mailbox 由 reader 写、mu 保护 | e2e/netsim 全绿；本机无 `-race`（见 §4 风险） | 无 `-race` 环境验证（记录为已知限制） |
| 分层依赖（protocol/transport 不依赖 zone/游戏；核心无 Eldmark 数据） | covered | `protocol/`、`transport/` 仅 stdlib + 相互接口；`zone` 只 import protocol/transport；tickfire 内无 eldmark 符号 | `go build` 三平台通过 | — |
| 依赖规则文档化 | partial | 依赖关系由代码现状体现 | — | 蓝图 A 的目录（`transport/udp/`、`simulation/`、`observability/`、`testkit/bot/`）与实际布局（UDP 在 `transport/transport.go`、metrics 在 `zone/`、bot 在 examples/eldmark）不一致，见 §3 |

### 1.2 关闭与 goroutine 清理（合同 §10）

| 条目 | 状态 | 代码证据 | 测试证据 | 缺口 |
|---|---|---|---|---|
| Close 唤醒 reader | covered | `transport.UDP.Close` 关闭 conn，阻塞中的 `ReadFromUDP` 返回错误；`ReadLoop` 收到 `ErrClosed` 退出 | 无直接测试 | 缺"关闭即唤醒"单测 |
| Close 等待 goroutine 退出 | missing | 无任何 `WaitGroup`/退出确认通道；`minimal-zone/main.go:77-78` 仅 `close(stop)` + `tx.Close()`，进程直接退出 | — | 关闭顺序竞态：stop 与 Close 无 join 点，goroutine 可能在进程退出中途被杀（合同 §10："Close 必须唤醒 reader 并等待 goroutine 退出"） |
| netsim 包装器关闭 | covered | `testkit/netsim.Close`：关 inner 后等待 `outDone`（pump 退出） | netsim 测试 | — |
| Zone graceful drain | missing | 无 drain API（停新 join→通知 client→保存→shutdown） | — | 合同 §10；v1 运维必需 |
| scheduler 有界追赶 | covered | `zone/scheduler.go`：落后记录 lag，超过 `MaxCatchUpIntervals=3` 重基线，不无限追帧 | **无 scheduler 测试** | 补 scheduler 单测（重置阈值、lag 统计、Sleep 精度容差）→ partial（实现 covered、测试缺） |

### 1.3 队列满时的行为（合同 §4）

| 条目 | 状态 | 代码证据 | 测试证据 | 缺口 |
|---|---|---|---|---|
| InputBatch latest-wins 有界 | covered | `session.PushLatestInput` 单槽覆盖 + `input_queue` ring64/lead≤30/替代策略 | `zone/input_queue_test.go` 7 项（窗口/去重/替代/ack/掩码/rewind） | — |
| 输入速率限制 | partial | `actor.collectInputs`：`InputBatchesPerSecond=200` | **tickfire 内无测试** | 补速率限制测试（超限计 `InputsRejected`、不阻塞） |
| ControlCommand 有界 | partial | `controlCh` 容量1024、`ControlDrainMax=256`；满时 `pushControl` **直接丢弃**仅 `IncControlDrops()` 计数（actor.go:676-681） | 无测试 | 合同 §4 要求"按类型定义拒绝、延后或断连行为，不能静默丢掉导致 session 泄漏"：丢一个 READY 只有计数，无按类型策略、无泄漏检测；需策略（如 READY/LEAVE 丢失→该 session 走 loading/timeout 兜底要显式测试） |
| 队列指标 | covered | `InputMailboxOverwrites`、`ControlDrops`、`InputsRejected` 均进 metrics | metrics 测试部分覆盖 | — |
| Tick 内 IO 不阻塞 | partial | 发送为同步 UDP write（OS 缓冲，通常不阻塞；缓冲打满时可短暂阻塞） | 无压力下单测 | 文档化发送阻塞语义与风险，或异步发送队列（见 P1-8） |

### 1.4 adapter 数据所有权（合同 §5）

| 条目 | 状态 | 代码证据 | 测试证据 | 缺口 |
|---|---|---|---|---|
| Step 每 tick 恰一次、无时钟/网络 IO | covered（约定） | `actor.step` 单次调用 `game.Step(tick, inputs, rewind)`；接口注释写明契约 | 两个实现（minimal-zone、eldmark）e2e | 无"恰一次"的 fake-game 锁定测试（见1.5） |
| Leave 幂等 | covered | `removeSession` 以 `StateClosed` 防重入 | eldmark 顶号/离开 e2e | 框架内无独立 Leave 幂等单测（P2） |
| DrainEvents 每事件只取一次 | covered（约定） | actor `fanoutEvents` 消费后 adapter 清空（两实现均 drain-and-clear） | eldmark e2e 单次伤害结算 | 无 fake-game 去重锁定测试（P0-4） |
| 快照只读、不泄漏可变 map 给异步发送 | covered | 发送在 actor tick 内同步完成，无异步 sender | — | 文档需明示该约束（P2 文档项） |
| 输入拒绝/game data error/fatal 分类；fatal 受控关闭不 panic | **missing** | `zone.Game` 全部方法**无 error 返回**；actor 无 `recover`——adapter panic 会杀死整个进程 | — | 合同 §5 明确要求错误分类与受控关闭；需接口/边界决策（P0-3） |
| 随机 seed 可注入、可重复 | covered | eldmark NPC brain 自带种子；minimal-zone 确定性 | 各自测试 | — |

### 1.5 Tick 顺序（合同 §4 七步）

代码对照 `actor.step`（actor.go:168-178）：drainControl→collectInputs→game.Step→fanoutEvents→sendSnapshots→retransmitEvents→housekeeping+metrics——**与合同七步一致（covered）**；neutral-input 由 `InputQueue.Take` 替代策略实现（测试 `TestInputQueueSubstitutesMissingInput` ✓）。

| 条目 | 状态 | 缺口 |
|---|---|---|
| 顺序被测试锁定 | **missing** | 无 fake transport + fake game 的顺序锁定测试（合同 §12 层3）：需断言七步次序、Step/DrainEvents 各恰一次、重复 EVENT_ACK 幂等（`handleEventAck` 的 `ack.Seq<=lastEventAck` 守卫目前无测试） |
| neutral-input 可插拔 policy | partial | 行为固定在 InputQueue 内，无 policy 接口；文档化或抽象（P2） |

### 1.6 事件重传与去重（合同 §6 event lane、§10）

| 条目 | 状态 | 代码证据 | 测试证据 | 缺口 |
|---|---|---|---|---|
| 有界重传 + EVENT_ACK | covered | `EventRetransmitTicks=6`、`EventMaxSends=30`、pendingEvts 裁剪 | eldmark e2e（扰动下单次结算、重传下事件到达） | 框架内（tickfire）无独立事件重传测试（P1） |
| 重复 ACK 幂等 | partial | `handleEventAck`：`ack.Seq<=lastEventAck` 直接返回 | **无测试** | 补重复/乱序 ACK 测试（P0-4 内） |
| 客户端 event 去重 | covered（eldmark 侧） | GoZoneTransport seen-set（m4 修复） | eldmark 图形 E2E | 属使用方，非框架项 |

### 1.7 AOI 接口（合同 §8）

| 条目 | 状态 | 代码证据 | 缺口 |
|---|---|---|---|
| VisibilityPolicy 接口（默认 all-visible） | **missing** | 现状是 `Game.EntityRecords(entity)`（每 recipient 全量），无独立策略类型、无进入/离开 spawn-despawn 语义钩子 | 按合同迭代顺序第一步：定义接口 + 默认全可见实现 + 测试（P1-6）；网格 AOI 属后续 |

### 1.8 metrics 精度（合同 §9）

| 条目 | 状态 | 代码证据 | 测试证据 | 缺口 |
|---|---|---|---|---|
| tick 分位数与 zero-sample 分离 | covered | `metrics.go`：非零样本环、`TickZeroSamples` 单列；`SetTickWindow`/`ResetTickPercentiles`（m4） | `metrics_test.go` 3 项 | — |
| 窗口/暖机/累计三层口径 | covered | 由 eldmark TestZoneLoad 消费并断言 | eldmark6 次复测 | 属使用方报告；框架 README应引用口径（P2） |
| scheduler lag / over-budget | covered | `MaxLag`/`LagResets`/`TicksOverBudget` | 无 scheduler 测试（见1.2） | — |
| per-client input/snapshot bytes | **missing** | metrics 仅 transport 级 BytesIn/Out，无按 session 字节统计 | — | 合同 §9 要求 per-zone per-client 字节（P1-8） |
| queue drops/overwrites per zone | covered | `InputMailboxOverwrites`/`ControlDrops`/`InputsRejected` | 部分 | — |
| non-zero conditional p99 命名 | covered | m4 报告已明确标注口径与算法 | eldmark TEST_RESULTS | 框架文档同步引用（P2） |

### 1.9 跨平台构建与测试分层（合同 §12、§13）

| 条目 | 状态 | 证据 | 缺口 |
|---|---|---|---|
| Windows/Linux（+macOS）构建 | covered | 本审计 `GOOS=linux/windows/darwin go build ./...` 全通过；纯 stdlib | — |
| CI（Windows/Linux go test + race job） | **missing** | 无 `.github/` | 合同 §12.8（P2-11） |
| `-race` | missing（环境） | 本机无 C toolchain，CGO 不可用 | CI 中跑（P2-11） |
| 层1 codec 单测 | partial | `codec_test.go` 黄金向量/畸形/按钮掩码（7项） | **序号 u32 绕回无测试**；NaN/Inf 当前无浮点字段（记录：未来 schema 需守卫） |
| 层2 scheduler/queue/session 并发 | partial | input_queue 有测（单goroutine）；session rate 无测；scheduler 无测；transport 无测 | 见 P1-9 |
| 层3 fake transport+game | **missing** | 无 | P0-4 |
| 层4 minimal-zone UDP e2e | covered | 2客户端 + 扰动 + 幂等握手（3测试） | — |
| 层5 eldmark E2E | covered（eldmark 仓库） | 移动/战斗/NPC/扰动/负载/轨迹 | — |
| 层6 网络扰动 | covered | `testkit/netsim` + minimal-zone impaired | — |
| 层7 benchmark/load | partial | eldmark `TestZoneLoad`（60Hz、三层口径）承载了框架负载 | tickfire 自身无可复现压测入口；**合同要求 benchmark 至少比较 30/60Hz，未做**（P1-10） |
| SemVer + CHANGELOG | missing | 无 CHANGELOG；现有 tag 为 m2-/m4-/m5- 里程碑式 | 合同 §11（P2-12） |
| golden wire vectors 双端锁定 | covered（跨仓） | tickfire codec 黄金向量 + eldmark/nakama 互锁 | — |

### 1.10 认证与 Nakama 边界（合同 §7）

| 条目 | 状态 | 代码证据 | 缺口 |
|---|---|---|---|
| AdmissionVerifier 接口 | partial | 现为 `zone.TicketVerifier`（语义一致、命名不同） | 决策：改名（breaking）或文档等价映射（P2-19） |
| Zone allocator / PersistenceHook 接口 | **missing** | runtime 无此类接口 | 合同 §7 要求核心只依赖这些接口——先定义空接口+fake（P1 内） |
| 密钥不进日志/客户端 | covered | tickfire 仅记录 reject reason；票据签发在 eldmark | eldmark secret 扫描历史通过 |

### 1.11 版本与发布（合同 §11）

| 条目 | 状态 | 缺口 |
|---|---|---|
| Eldmark 依赖明确 tag 而非本地 replace | missing | eldmark go.mod 仍是 `replace ../../tickfire`（开发期允许，发布前切 tag，P2-12） |
| wire 协议独立版本化 + handshake 兼容范围 | partial | header 有 protocolVersion、握手校验版本（eldmark 侧），无"兼容范围"声明（P2） |

## 2. 蓝图 vs 实际结构的冲突（按 DEVELOPMENT_BLUEPRINT 头部要求记录，不静默选边）

| 蓝图 A 声明 | 实际 | 处理建议 |
|---|---|---|
| `transport/udp/` 子包 | `transport/transport.go` 内含 UDP 实现 | 保留现状并改蓝图，或拆包（breaking 小）——P2 决策 |
| `zone/manager.go`、`zone/replication.go` | 无 manager；重传逻辑在 `actor.go`/`session.go` | 以"补 manager"为准（P1-5），replication 归 actor/session 并改蓝图注记 |
| `simulation/`、`observability/` 包 | 无；Game 接口在 `zone/game.go`，metrics 在 `zone/metrics.go` | v1 保持合并布局，改蓝图（避免为目录而拆包） |
| `testkit/bot/` | bot 在 examples 与 eldmark 内 | 将来通用 bot 抽到 testkit（P2），先改蓝图 |
| 蓝图 B5 接口名（ValidateJoin/ConsumeInput/StepZone/BuildSnapshot/DrainEvents/SaveCriticalEvent） | 现为 Join/Leave/Step/DrainEvents/OwnState/EntityRecords | **以当前代码为准**（两个使用者在用），蓝图 B5 标注"历史草案，现行接口见 zone/game.go" |
| 合同 §6 `ReadDatagram(ctx)`/`Send(ctx,...)` | 现接口无 ctx | **已决议（DR-001，2026-12-14）**：保持无 ctx 接口，取消语义=Close；合同 §6 已在 docs/ARCHITECTURE_V1.md 与根 TICKFIRE_ARCHITECTURE.md 同步修订；ctx 变体留待 v1.0 出现真实需求时按 §11 breaking 引入 |

## 3. 带优先级的修复任务（本轮只提交清单，不实施）

### P0 —— v1 正确性与安全地基（✅ 已完成，见 §0）

1. **关闭与 goroutine join**：transport Close/stop 统一等待 reader+actor 退出（WaitGroup 或 err channel），`minimal-zone` 与 eldmark 的 main 改为先 stop 后 Close 并 join；新增 shutdown 测试（Close 后 goroutine 数归零、无泄漏、Read 返回 ErrClosed）。〔合同 §10；缺口1.2〕
2. **ControlCommand 满策略**：按类型定义满载行为（READY 丢失→显式 reject/走 loading 超时兜底并测试；LEAVE 丢失→timeout 兜底；AUTH 丢失→客户端重试），补"control 满不泄漏 session"测试与 `ControlDrops` 分类型指标。〔合同 §4；缺口1.3〕
3. **adapter 错误边界**：决定 Game 接口错误通道或 actor 侧 `recover`+受控 Zone 关闭（错误分类：输入拒绝/数据错误/fatal），配 fake-game panic 恢复测试；禁止 panic 直接杀进程。〔合同 §5；缺口1.4〕
4. **Tick 顺序与事件去重锁定测试**（fake transport + fake game）：断言七步次序、Step/DrainEvents 恰一次、重复/乱序 EVENT_ACK 幂等、neutral-input 替代。〔合同 §4/§10/§12 层3；缺口1.5/1.6〕

### P1 —— v1 结构完备（✅ 大部分完成，见 §0b；剩余项并入 P2）

5. **Zone manager + runtime 装配 + graceful drain**：多 Zone 启停/路由/停新 join→通知→关闭，manager 单测。〔合同 §2/§10；缺口1.1〕
6. **VisibilityPolicy 接口**（默认 all-visible，包住现有 EntityRecords）+ 进入/离开可见性的 spawn/despawn 测试钩子。〔合同 §8；缺口1.7〕
7. **transport ctx 冲突决策**：✅ 已完成（DR-001，见 architecture/DECISIONS.md）——保持无 ctx 接口、合同 §6 已修订、零代码变更。〔缺口1.10/§2 冲突表〕
8. **per-client 字节指标**（每 session input/snapshot bytes）+ 发送阻塞语义文档化；评估 tick 内异步发送队列。〔合同 §9/§4；缺口1.8/1.3〕
9. **补齐层2 测试**：scheduler（有界追赶/lag）、session 速率限制（200/s、auth60/min）、transport UDP（收发/统计/关闭唤醒）。〔缺口1.2/1.3/1.9〕
10. **tickfire 自带可复现压测**：本地60Hz bot 入口 + **30/60Hz 对比**报告（样本数/zero/分位数/queue/CPU/内存/流量），不依赖 eldmark 仓库。〔合同 §9/§12 层7；缺口1.9〕

### P2 —— 发布、运维与泛化

11. ✅ CI：`.github/workflows` Windows/Linux `go test` + race job（见 §0c，run 49312704494）。〔§12.8〕
12. ✅ CHANGELOG + SemVer tag（v0.2.0，见 §0e）；eldmark `replace` → 明确 tag（eldmark `9984f07`）；wire 兼容范围声明（README 协议节）。〔§11〕
13. 第三个非 Eldmark 玩法 example（泛化验证，MIGRATION_PLAN 要求）。〔§13〕（✅ P1 已完成，见 §0b）
14. ✅ codec 序号 u32 绕回测试（见 §0c）；未来浮点字段的 NaN/Inf 守卫（仍开放）。〔§12 层1〕
15. ✅ README 补 quickstart/协议/安全边界/扩展指南/非目标（见 §0e，2026-12-14）。〔§13〕
16. ✅ 蓝图结构与本文 §2 冲突表的文档修正（结构树随 P1/Phase A/B 更新、B5 注记、§2 各行均有决议）。〔§2〕
17. ✅ buffer ownership/阻塞语义/错误分类集中成文（README 公共 API 节 + 协议安全节，见 §0e）。〔§13〕
18. ✅ neutral-input policy 与 TicketVerifier→AdmissionVerifier 命名决策（见 §0c、DR-002）。〔§7/§4〕
19. ✅ PersistenceHook/allocator 最小接口 + fake（见 §0c、DR-003）。〔§7〕

## 4. 已知环境限制（不计入代码缺口，但影响验收）

- 本机无 C toolchain：`-race` 不可跑——P0 全部完成后需在 CI/有 toolchain 环境补 race 验证。
- 时钟粒度 ~0.1–1ms：空载 tick 时长读零，metrics 以 zero-sample 单列（已处理）。
