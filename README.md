# TickFire: Go Dedicated Zone Runtime

[![ci](https://github.com/tangfire/tickfire/actions/workflows/ci.yml/badge.svg)](https://github.com/tangfire/tickfire/actions/workflows/ci.yml)

求职项目一。可复用的 Go 专用 Zone server 运行时，面向高频实时动作游戏的权威模拟职责：
UDP transport、版本化二进制协议、单写者 Zone actor、固定 Tick、玩家输入队列、状态快照、
事件、metrics 与测试工具。账号、匹配、社交、存档不在此框架内——那是 Nakama 的职责
（见 FRAMEWORK_CHOICES.md）。

代码从 Eldmark Online（项目二）的真实移动/攻击链路中抽取，通过三个独立使用者验证接口：
`examples/minimal-zone`（移动圆点）、`examples/projectile-arena`（投射物竞技场）与
`eldmark-online/go-zone-server`（Eldmark 玩法适配）。

## Quickstart

要求 Go 1.23+（go.mod 声明 1.23.2），零第三方依赖。

```bash
git clone https://github.com/tangfire/tickfire && cd tickfire
go test ./...                                        # 全部单测 + 两个 example 的 UDP 端到端
go run ./examples/minimal-zone -addr 127.0.0.1:24702 -zone minimal
# 另开终端以 CLIENT_AUTH(ticket="dev:Ana") 入区；协议见根目录 PROTOCOL.md
```

作为依赖引用（发布配置，不使用本地 replace）：

```go
require github.com/tangfire/tickfire v0.2.0
```

每次 push/PR 的 CI（`.github/workflows/ci.yml`）跑 Linux/Windows 测试与
gofmt/vet、两个 example 的独立测试步骤、Linux `-race` 和三平台交叉构建。

## 构建与测试

```bash
go build ./...
go test ./...            # protocol/zone/netsim 单测 + 两个 example 的 UDP 端到端
go test -run TestMinimalZoneTwoClients -v ./examples/minimal-zone/
go test -run TestMinimalZoneImpaired -v ./examples/minimal-zone/   # 80ms RTT ±15ms 抖动 5% 丢包 3% 重复
go test -run TestProjectileDuelOverUDP -v ./examples/projectile-arena/   # 第三个玩法：投射物对战
go test -run TestLoadTickRates -v ./examples/minimal-zone/   # 30/60Hz 压测（JSON 落 test-results/load/）
go test -run TestLoadReplication64 -v ./examples/minimal-zone/   # 64人复制压测：每帧63记录→2分片、assembler 完整性与逐客户端分布
go test -run 'TestEventAck|TestJoinEvents' -v ./zone/            # 逐事件ACK（含绕回在途）+ 迟加入定向投递
```

## 运行示例

```bash
# 示例一：移动圆点（minimal-zone）
go run ./examples/minimal-zone -addr 127.0.0.1:24702 -zone minimal
# 示例二：服务器权威投射物竞技场（projectile-arena，只用公共 API）
go run ./examples/projectile-arena -addr 127.0.0.1:24705 -zone arena
# 另开终端取票验证（两个示例都使用 dev:<name> 形式的开发票据）：
# 客户端以 CLIENT_AUTH(ticket="dev:Ana") 入区；协议见根目录 PROTOCOL.md
# Ctrl+C 关闭：runner.Stop() join actor/reader 并释放端口
```

## 结构

| 包 | 职责 |
|---|---|
| `transport/` | Datagram transport 接口 + 标准库 UDP 实现（含收发计数） |
| `protocol/` | 26 字节小端 header、AUTH/WELCOME/INPUT/SNAPSHOT/EVENT/READY/LEAVE/PING 编解码、畸形输入拒绝、黄金向量测试 |
| `zone/` | 单写者 actor（固定 Tick 顺序：控制→输入→模拟→事件→快照→重传→清理）、有界输入队列（窗口/去重/替代）、latest-wins 邮箱 + 关键/普通双控制队列、有界追赶调度器、per-session 事件重传+ack、metrics（tick 分位数、时钟粒度样本单列、per-client 流量） |
| `zone.Runner` | 每 Zone 启动/停止/join：`Start` 拉起 actor+reader，`Stop` 幂等地关 transport 并等待两者退出（端口释放）；`Actor.Done` 覆盖正常停止与 fatal 错误 |
| `zone.Manager` | 多 Zone 注册表：`StartZone/Zone/ZoneIDs/StopZone/StopAll/DrainZone`；graceful drain 拒新 join、超时强停 |
| `zone.VisibilityPolicy` | 快照可见性钩子：默认 `AllVisible`；`GridAOI`（aoi.go）为方格 AOI——游戏侧注入 `PositionProvider` 提供坐标（DR-004），进入/离开与 spawn/despawn 跟随 provider，无跨 tick 缓存 |
| `zone.hooks` | `PersistenceHook`（会话起止通知，接在 actor 上）、`ZoneAllocator`/`StaticAllocator`（控制面分配接缝，v1 不进 actor 调用链，见 architecture/DECISIONS.md DR-003） |
| `zone.Game` | 游戏适配接口（Join/Leave/Step/DrainEvents/OwnState/EntityRecords）；可选 `zone.JoinEvents`（v0.4.0）：迟加入名册**定向投递**给加入者，复用同一序号/重传/ACK 路径，避免全量名册广播的 O(N²) 重发；`zone.AdmissionVerifier`（原 TicketVerifier，弃用别名保留至 v1.0）为进区验签接口 |
| `testkit/netsim` | 传输扰动包装器：可复现的延迟（RTT/2 ± 抖动）、丢包、重复（固定种子），双方向计数供测试断言 |
| `examples/minimal-zone` | 第二个使用者：移动圆点 + 双客户端 UDP 验收（含扰动链路）+ 30/60Hz 压测 |
| `examples/projectile-arena` | 第三个使用者：服务器权威投射物竞技场，单元测试 + 双 bot UDP 对战验收 |

## 公共 API 与错误语义（v1）

- **生命周期**：`zone.Start(tx, actor) *Runner` → `runner.Stop()`（幂等）：关闭
  stop、关闭 transport（唤醒阻塞中的 reader）、**等待 actor 与 reader 两个
  goroutine 退出**后返回，端口随即可重绑；`Actor.Done()` 在正常停止与 fatal
  错误时都会关闭。直接使用 `Run/ReadLoop` 的旧方式仍可用，但没有 join 点。
- **控制队列策略**：AUTH/READY/LEAVE 走独立有界关键队列并每 tick 优先排空；
  满载按类型计数（`ControlDropsCritical`/`ControlDrops`）且有定义回退——
  AUTH 丢失由握手重传恢复、READY 丢失由 LoadingTimeout 踢出（绝不留下半创建
  的 InWorld session）、LEAVE 丢失由静默超时兜底；队列深不等于丢弃（不虚增计数）。
- **Game 错误边界**：`zone.Game` 在 v1 不含 error 返回（改动会破坏现有使用者）。
  分类为——输入拒绝/速率超限 → metrics；Join 拒绝 → 返回 false（REJECT）；
  **adapter panic → `safeStep` 恢复、记 `AdapterPanics`、带栈日志并停止该
  Zone**，`Runner` 随之关停 reader/transport，**进程存活**。fatal 不 panic 杀进程。
- **graceful drain**：`Manager.DrainZone(id, timeout)` 置 draining（新 AUTH 得
  RejectFull("zone draining")、drain 中 READY 被拒）、等在区会话离开或超时后
  Stop。v1 尚未给已在区内的会话推送 drain 通知（协议无 NOTICE 消息，已记入
  IMPLEMENTATION_GAP）。
- **可见性**：`Config.Visibility`（默认 `AllVisible`）按 recipient 过滤快照；
  AOI 的空间知识留在游戏侧（框架只传 entity id）。
- **每客户端流量**：`Report.SessionTraffic`（id/bytes_in/bytes_out/
  inputs_accepted，每 tick 重建快照）；Auth 报文早于 session 不计入。
- **Tick 调度**：落后记录 lag，超过 3 个周期重基线、不无限追帧；tick 分位数只
  统计非零样本（`TickZeroSamples` 单列），窗口口径用 `SetTickWindow` 预分配环。
- **扩展钩子**：`Config.Persistence`（`PersistenceHook` 会话起止通知，nil 关闭，
  实现须非阻塞）、`Config.NeutralInput`（静默 tick 的 neutral-input policy，
  nil = 默认替代行为不变）、`zone.ZoneAllocator`（控制面寻址接缝）。
  验签接口按合同命名为 `zone.AdmissionVerifier`（`TicketVerifier` 为弃用
  别名，保留至 v1.0）。
- **buffer ownership 与阻塞语义**：`ReadDatagram` 返回的 `Data` 由 transport
  分配、归调用方所有；`Send` 把 datagram 写入内核缓冲后即返回（不保证送达、
  不做应用层重试），可靠事件靠 event lane 的有界重传+ACK。tick 内发送是同步
  UDP write——正常不阻塞，对端缓冲打满时可能短暂阻塞（已知限制；tick 内异步
  发送队列属后续）。取消原语是 `Close`（DR-001，唤醒阻塞读并 join）。

## 扩展指南（接入一个新玩法）

1. **实现 `zone.Game`**（zone/game.go）：`Join`（READY 时建实体，可拒绝）、
   `Leave`（幂等）、`Step`（每 tick 恰一次，不读时钟、不做网络 IO）、
   `DrainEvents`（每事件只取一次）、`OwnState`、`EntityRecords`（快照期间只读）。
   游戏规则（移动/战斗/AI/掉落）全部留在实现里，TickFire 不含任何玩法逻辑。
2. **实现 `zone.AdmissionVerifier`**：校验短期 ticket（签名/过期/zone/防重放），
   返回 `zone.Identity` 与 `protocol.Reject*` 码；密钥只留服务端。
3. **装配**：`transport.ListenUDP(addr)` → `zone.NewActor(Config{...}, game, tx)`
   → `zone.Start(tx, actor)`；停服用 `runner.Stop()`（join actor+reader 并释放
   端口）。多 Zone 用 `zone.Manager`（`StartZone/DrainZone/StopAll`）。
4. **按需接可选钩子**（Config 字段，nil 全部等于现行为）：`Visibility`
   （`AllVisible` 默认，或 `GridAOI(cellSize, view, posProvider)`）、
   `NeutralInput`、`Persistence`、`MaxSessions/TickRate/Logger/Metrics`；
   `zone.ZoneAllocator` 给 launcher/控制面选 Zone 地址。
5. **验收阶梯**：Game 单测 → fake transport+fake game 锁 tick 顺序
   （参考 zone/actor_order_test.go）→ 双客户端真实 UDP e2e
   （参考两个 example）→ 需要时用 `testkit/netsim` 加扰动复跑。

## 协议与安全边界

- **wire 协议**：26 字节小端 header + 类型化 payload，**DRAFT v3**
  （v2 = 快照分片 `MSG_SNAPSHOT_PART` + 逐事件 `EVENT_ACK`；v3 = SPAWN
  事件携带 `Realm`/`Flags`（bit0=本人），仅该分支 +2B；v1/v2 消息布局
  除 SPAWN 外不变，握手按 `Version` 拒绝不匹配方）。黄金向量由 Go
  （`protocol/codec_test.go`，含 u32 序号绕回与 v3 版本字节）与 Godot
  客户端测试双端锁定（Godot 侧随 eldmark 仓库升级到 v3）。最大 datagram
  1200 B，快照预算 `84 + 20×n`：**单帧 ≤55 条实体记录，超出按记录原序
  切分为 `MSG_SNAPSHOT_PART`**（同 tick/own-state，合同
  `docs/ARCHITECTURE_V1.md` §6），解码拒绝错误长度/未知类型/截断/超限输入。
- **逻辑 lane**：input（tick 窗口/去重/替代）、state（快照可被更新覆盖，
  客户端忽略旧 snapshot；分片帧由 `protocol.SnapshotAssembler` 收齐后整帧
  应用，缺片由下一完整帧收敛）、
  event（有界重传 + **逐事件 EVENT_ACK**（每个 seq 单独确认，重复/迟到
  ack 为 no-op，不回退确认边界）+ seq 去重）、control（AUTH/READY/LEAVE/PING，
  关键队列优先、满载有定义回退）。
- **安全边界**：票据验签在游戏侧 `AdmissionVerifier` 完成；TickFire 不接触
  签名密钥、日志不打印 ticket/secret；每地址 auth 限速、每会话输入速率限制、
  所有队列有界；adapter panic 被恢复为受控停 Zone（进程存活）。
- **版本**：Go module 走 SemVer + CHANGELOG；协议 `Version`/`SimVersion`
  独立于 module 版本，握手时校验兼容范围。

## 职责边界（诚实声明）

- 只在「Zone 内高频权威模拟」这一职责上针对动作游戏设计；不宣称整体优于 Nakama，
  也不宣称未经同机同玩法 benchmark 验证的性能优势。
- 不含账号/匹配/社交/存档、无缝大世界切区、物理引擎。AOI 只有实例房规模的
  最小 `GridAOI`（每次 Filter 重建 cell 桶，无进入/离开事件通知与持久化空间
  索引），开放大世界的空间划分仍属游戏侧。快照分片只解决**帧内**记录超预算
  的重组；跨帧的 AOI 进入/离开可见集事件通知、增量/差量复制、按兴趣裁剪的
  spawn/despawn 仍属后续（POC 边界，合同 §6/§8）。
- 可靠事件用「有界重传 + ack」，不实现通用可靠 UDP/拥塞控制/加密。
- 空载 tick 工作时长可能低于主机时钟粒度（本机约 0.1–1ms），metrics 以
  `tick_zero_samples` 单列，percentile 只统计非零样本。
- 压测与负载数字均为本机单进程口径（bot 与 Zone 同进程），不外推生产容量。

## 来源

- 设计与实现源自本工作区 Eldmark 迁移项目（eldmark-original 上游为 MIT/自有许可，见其 LICENSE）。
- 协议布局遵循 IMPLEMENTATION_BLUEPRINT.md B4；接口边界遵循 B5 与现行 zone/game.go。

## V1 架构与开发路线

- docs/ARCHITECTURE_V1.md 定义 TickFire v1 的模块职责、Tick 顺序、Game adapter、网络、AOI、可靠性和验收标准。
- docs/DEVELOPMENT_BLUEPRINT.md 提供代码目录、实现顺序、消息协议草案与测试步骤
  （与架构合同冲突处已按现行代码修正，冲突记录见 architecture/IMPLEMENTATION_GAP.md）。
- architecture/DECISIONS.md 记录冲突决议与兼容方案（transport ctx、verifier
  命名、allocator 接缝、AOI 形态）；IMPLEMENTATION_GAP.md 按阶段记录修复与门禁。
- v1 工作按分支推进并已合并 main 发布 **v0.2.0**：审计（v1/framework-audit）→
  P0 → 运行时能力（v1/p1-runtime）→ 第三个示例（v1/projectile-example）→
  API 收尾（v1/api-stabilize）→ 网格 AOI（v1/aoi-grid）→ 发布（v1/release-prep）。
  剩余框架缺口（单 socket 路由、drain NOTICE、进入/离开 AOI 事件、大世界空间
  索引等）见 architecture/IMPLEMENTATION_GAP.md。
