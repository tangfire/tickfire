# 实施蓝图：先跑游戏切片，再抽成框架

本文件面向需要明确步骤的执行智能体。遇到代码/API差异时先查依赖版本源码和测试，不可猜 API。

TickFire v1 的规范性架构合同见 TICKFIRE_ARCHITECTURE.md。本文件的目标目录、输入协议草案和测试步骤须服从该架构。两者冲突时，先按当前代码和测试识别冲突，在 architecture/IMPLEMENTATION_GAP.md 记录并修正文档，不可由执行者静默选一套。

## A. 交付结构

    tickfire/
      go.mod
      .github/workflows/ci.yml   # Linux/Windows go test + race + 三平台 build
      transport/
        transport.go             # 传输接口 + 标准库 UDP 实现（v1 合并为单文件，
                                 # 原草案的 udp/ 子包未拆——见 IMPLEMENTATION_GAP §2）
        transport_test.go        # 收发/统计/Close 唤醒阻塞读单测
      protocol/
        protocol.go              # 常量、header/消息类型
        codec.go                 # 编解码、大小/类型/畸形拒绝、黄金向量
      zone/
        manager.go               # Zone 注册表 + graceful drain
        runner.go                # 每Zone启动/停止/join（goroutine 等待）
        actor.go                 # 一个Zone单写者与固定Tick（含 fatal 恢复）
        session.go               # session/address/流量与速率窗口
        input_queue.go           # bounded tick input queue + neutral-input policy
        visibility.go            # VisibilityPolicy（默认 all-visible）
        aoi.go                   # GridAOI 方格 AOI（PositionProvider 注入坐标）
        hooks.go                 # PersistenceHook / ZoneAllocator 最小接口
        metrics.go               # tick分位数/计数/per-client 流量
      testkit/
        netsim/                  # 可复现网络扰动（延迟/抖动/丢包/重复）
      examples/
        minimal-zone/            # 移动圆点 + UDP/扰动/压测
        projectile-arena/        # 第三个玩法：服务器权威投射物竞技场
      architecture/
        IMPLEMENTATION_GAP.md     # 审计差距与修复记录
        DECISIONS.md             # 决策记录（冲突决议 + 兼容方案）

    eldmark-online/
      godot-client/              # 从上游复制的Eldmark Godot客户端副本
      nakama-server/             # Nakama Go runtime plugin
      go-zone-server/            # Eldmark game adapter，依赖tickfire
      compose.yaml
      docs/

开发期用Go workspace或本地replace连接两个Go项目。各自有README、测试和可启动入口。原始项目 eldmark-original/ 保持只读。

## B. TickFire 第一版架构

### B1. 每个Zone单写者

- 一个UDP读循环解码packet并根据session/zone id路由。
- 每个Zone一个actor goroutine独占其players/entities/projectiles/tick状态，其他goroutine不直接写状态。
- actor有有界输入队列。队列满时优先覆盖同一玩家更旧的移动输入或丢弃过期包，不允许无界增长。
- 每Tick固定顺序：取输入 → 校验/排队 → 推进模拟 → 碰撞/战斗 → 产生事件 → 构建快照 → 发包 → 采样耗时。
- 第一个可运行版本用1 Zone / 2–8 players / 简单空场地，目标tick 60Hz。另测30Hz。记录tick p50/p95/p99/max。只有tick p99落在tick budget内才选默认频率。

### B2. Transport选择原则

- transport接口独立于Zone actor及游戏逻辑，至少支持收UDP datagram、发datagram、Close和统计。
- 第一Spike可用Go标准库 net.PacketConn 跑raw UDP，便于清楚观察packet。
- 评估可靠消息需要时，可比较现成可靠UDP库，例如kcp-go。但KCP是可靠、有序字节流，丢包可能阻塞后续消息，不能把所有快照和输入都放进同一条有序流。
- 也可检查ENet-compatible Go实现，但必须先验维护状态、Godot SceneMultiplayer wire compatibility和许可，不能仅因名字包含ENet就认为可兼容。
- 选型报告要含CPU/内存、loss、RTT、消息类别语义和跨平台测试。不要自己设计加密算法或通用拥塞控制。
- 可把raw unreliable datagram用于input/snapshot，critical event用有限重发/ack，或者用单独可靠transport。具体设计由实测spike决定并写进PROTOCOL.md。

### B3. 固定Tick时钟

- TickRate配置默认60，测试30/60。
- 采用Go monotonic timer/固定周期scheduler。不能每收到一个包就直接推进模拟。
- 允许Tick调度落后时记录lag和超预算，不允许无限追帧造成长时间卡死。
- 外部IO不在actor Tick中阻塞。
- 一个tick的输入截点与超时替代策略写清楚。过期输入不能倒灌当前状态。

### B4. 输入和快照的基线协议草案

先用版本化二进制 codec，字段有固定长度、大小限制和测试向量。下列字段可在实现前调整，但一旦两端开始联调就冻结版本。

Header 草案包含 magic(2B)、protocolVersion(1B)、messageType(1B)、flags(2B)、sessionId(8B)、sequence(4B)、ack(4B)、ackBits(4B)。最大UDP datagram目标不超过1200B。

消息草案：

| 消息 | 方向 | 基本字段 |
|---|---|---|
| CLIENT_AUTH | Client→Zone | signed ticket、client nonce、protocol/build id |
| SERVER_WELCOME | Zone→Client | session/net id、zone id、server tick、spawn state、sim version |
| INPUT_BATCH | Client→Zone | latest sequence、2–4个 tick-indexed inputs、move vector、yaw/pitch、button mask |
| SNAPSHOT | Zone→Client | server tick、last processed input seq、local authoritative state、nearby entities、snapshot id |
| EVENT | Zone→Client | event seq、tick、type、entity ids、server-decided payload |
| EVENT_ACK | Client→Zone | last event seq / ack bits |
| READY/LEAVE/PING/PONG | 双向 | load-ready、disconnect intent、tick/RTT probes |

INPUT_BATCH应冗余发送最近若干输入，使一次UDP丢包不会丢掉唯一输入。服务器按tick/seq去重、拒绝超窗口输入。SNAPSHOT可丢弃旧快照，保留最新状态。关键事件有ack或在snapshot中以事件序号确认，不得假定UDP会可靠送达。

### B5. Zone/Game Adapter

> **现行接口以 `zone/game.go` 为准**（Join/Leave/Step/DrainEvents/OwnState/
> EntityRecords，已被 minimal-zone、projectile-arena 与 Eldmark 三个使用者
> 验证）。下面的清单是最初草案，保留作背景；冲突处已在
> architecture/IMPLEMENTATION_GAP.md §2 记录，不再由执行者自行取舍。

tickfire不直接依赖Eldmark结构。对游戏逻辑提供清晰接口：

- ValidateJoin / OnJoin / OnLeave。
- ConsumeInput(entity, tick, input)。
- StepZone(tick, dt)。
- BuildSnapshot(recipient, tick)。
- DrainEvents(recipient)。
- SaveCriticalEvent(event) 或通过应用层接口投递可靠持久化。

Project 1 minimal-zone示例实现移动方块与加入离开。Eldmark Project 2实现adapter，framework本身不包含Eldmark职业、道具和剧情规则。

## C. Nakama Control-plane 集成

### C1. 分工

- Nakama accounts/session确认玩家身份。
- Nakama Go RPC给已认证用户匹配/创建game match，并返回Zone endpoint与短期ticket。
- Nakama Match label/Storage可保存Zone绑定与公开metadata，不存每tick世界状态。
- Go Zone只信任已验证ticket。客户端不能直接声明合法user id、character id、realm或权限。

### C2. Ticket安全草案

由Nakama Go runtime签发短期HMAC ticket，claim至少含userId、characterId、realm、zoneId、matchId、issuedAt、expiresAt、nonce、protocolVersion。密钥只在Nakama服务端和Go Zone环境变量中。

Go Zone验证签名/expiry/zone/protocol、限制nonce replay、检查单账号会话政策，再创建Zone session。Ticket须足够短，必要时通过一次性consume/lease防止重复登录。不得将Nakama server key或ticket签名密钥打包到Godot客户端。

### C3. Go Zone注册

MVP可用本机静态endpoint配置先打通。随后添加Go Zone启动时register、定时heartbeat、capacity/health报告、draining和shutdown。注册接口要使用server-to-server secret/mTLS或等价认证，不能只依赖公开的Nakama client key。

先确定本地开发票据/匹配流程，不要为了抽象部署云调度阻塞核心 gameplay。

## D. Godot客户端改造顺序

1. 复制上游Eldmark客户端到 eldmark-online/godot-client/。不改 eldmark-original。
2. 新增 NakamaClient adapter，先只实现登录、RPC、session保存/刷新和match分配UI。
3. 保留旧 NetTransport，以接口形式保留 A/B 模式。
4. 新增 GoZoneTransport adapter，使用PacketPeerUDP或选定可复用transport；完成AUTH/WELCOME/PING。
5. 用新 Go Zone协议实现输入与snapshot。客户端不得发送坐标/health/伤害/命中结果。
6. 双连接路径下，先通过Nakama获取ticket，再连接Go Zone；收到Zone spawn后进入游戏场景。
7. ClientPrediction/RemoteInterpolator只处理状态表现。服务端事件是伤害/死亡/堡垒等结果的最终依据。
8. 加网络面板，显示Nakama状态、Zone连接、RTT、server tick、last input seq、snapshot rate、校正次数、事件seq。

## E. 两个项目的交付门槛

### Project 1: TickFire

- Go module能单独 go test ./... 和启动minimal-zone。
- Zone actor无data race，bounded queue行为有测试。
- input/session lifecycle、Tick scheduler、packet codec、snapshot/event ack、rate limiting和metrics有单测。
- 至少两个不同example/game adapter使用公共接口，避免框架只是一层Eldmark wrapper。
- 提供可复现的小型压测，报告硬件、clients、pps、bytes/sec、tick p99、丢包设置和局限。

### Project 2: Eldmark on Go Zone

- Nakama用户登录、match/zone allocation、short-lived ticket全程有效。
- 两个Godot进程通过新Go UDP Zone真实游戏。
- 至少完成Eldmark移动、一个近战、一个投射物/远程攻击、命中伤害、死亡/重生一个闭环。
- 不通过客户端上传结果；伪造坐标、伤害、冷却、user id均被忽略/拒绝。
- 断线重连、旧ticket重放、过期ticket和版本不兼容有自动化测试。
- 截图/录屏和TEST_RESULTS记录可复现。

## F. 智能体每天必须更新

- PROGRESS.md：按Project 1/Project 2分别报告状态。
- MIGRATION_MATRIX.md：精确原始路径→新目标路径→验证命令→结果。
- PROTOCOL.md：每次协议改变都更新版本、codec测试和兼容性说明。
- TEST_RESULTS.md：命令、机器/版本、测试数量、实际连接客户端数与失败项。

任何README、简历描述不能超过PROGRESS和TEST_RESULTS实际证据。



