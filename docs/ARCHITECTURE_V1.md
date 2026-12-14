# TickFire v1 架构决策

本文定义 TickFire 的目标边界和组件契约，供实现智能体按此开发。它不声称 TickFire 是“原神服务器”或已达到生产级成熟度。目标是一个可复用、可独立部署的 Go 专用实时 Zone Server Runtime，支持 Zone-based high-frequency action games。

## 1. TickFire 解决什么问题

TickFire 的输入是客户端实时数据包和游戏适配器，输出是权威状态快照、可靠 gameplay events 和 Zone 生命周期指标。

TickFire 提供游戏服务器运行时：

- realtime connection/session lifecycle；
- transport adapter；
- versioned packet protocol；
- fixed-tick Zone actor；
- input buffering/validation/backpressure；
- snapshot/event replication；
- per-client visibility policy hook；
- metrics, load/test harness。

游戏项目自己提供规则：

- 玩家/怪物/投射物状态；
- 移动、物理、战斗、AI、地图机制、掉落；
- Zone-specific validation and event payload。

TickFire 不提供账号、社交图、商城等平台业务，不提供3D物理/地图编辑器/动画系统，也不自动提供MMO分片、无缝跨Zone迁移或玩家容量保证。Nakama和TickFire解决的职责不同，TickFire不需要全面替代Nakama。

## 2. v1 使用场景

v1目标是一个进程运行多个独立Zone；每个Zone有一个单写者actor和独立tick/state。不同Zone可并行。游戏规则通过adapter注入。

    Godot/Unity/Custom Client
         │ realtime packets
         ▼
    TickFire process
      UDP transport / packet codec
      session router / admission verifier
      ├─ Zone actor A (state A, tick A)
      ├─ Zone actor B (state B, tick B)
      └─ Zone actor N
           ├─ Game adapter supplied by game
           └─ visibility policy / persistence hooks

    External control plane (Nakama or other service)
      login / matchmaking / player data / social / zone allocation

框架容量由benchmark产生，不写死任何产品容量。每个transport/zone/game adapter组合记录tick p50/p95/p99/max、zero samples、over-budget、硬件、tick rate、玩家/实体、消息/秒、带宽和持续时间。

## 3. 组件层次与依赖规则

- protocol包不依赖zone或游戏。
- transport包不依赖zone或游戏，只处理datagram/address/close/stats。
- zone包依赖protocol和transport接口，不依赖某个游戏。
- 游戏adapter依赖zone公开的游戏接口和protocol类型。
- runtime/launcher负责装配transport、zone manager、admission verifier、metrics和logger。
- Nakama实现放在具体游戏控制面adapter或启动层，不让TickFire核心强依赖Nakama。
- Eldmark专有数据、NPC/堡垒规则不能进入TickFire核心。

每个Zone actor是该Zone state的唯一写者。Reader、管理API和persistence worker不能直接改sessions/world，只能投递有界command或input。

## 4. 每Tick固定顺序

顺序是v1 API行为的一部分，测试需要锁定：

1. 采集并限量处理control commands。
2. 为每个session取本Tick输入，校验窗口/重复/速率。输入缺失时调用neutral-input policy。
3. 对本Tick输入调用game adapter Step。
4. 读取本Tick产生的gameplay events。
5. 根据visibility policy为每个session生成snapshot。
6. 发送snapshot与有界重传events。
7. 超时清理sessions并统计tick和队列。

InputBatch是高频、允许覆盖旧移动意图的数据。队列满时按有界latest-wins/tick-ring规则处理，不能无界排队。ControlCommand有界且按类型定义拒绝、延后或断连行为，不能静默丢掉导致session泄漏。IO不能在Tick内阻塞。scheduler落后时记录lag并有界reset，不无限追赶。

## 5. Game adapter契约

当前zone.Game已有Join/Leave/Step/DrainEvents/OwnState/EntityRecords。v1要把隐含契约写明：

- Join在READY时创建实体，返回entity ID或明确拒绝。
- Leave幂等，重复调用不会重复结算或残留实体引用。
- Step(tick, dt, inputs, rewind)每次恰调用一次，不读系统时钟、不做网络IO、不跨Zone改状态。
- 每个输入只消费一次或按明确替代策略重复。adapter不负责解析socket packet。
- DrainEvents每个事件只取出一次。actor可以向多个client fanout，但业务结算不能重复。
- Snapshot数据在调用期间只读，不能把adapter内部可变map泄漏给异步sender。
- Zone start/drain/stop有明确hook或应用层协调接口，外部IO结果不可同步阻塞Tick。
- 输入拒绝、game data error和fatal zone error分类清楚，fatal error走受控关闭/报警，不panic杀进程。

核心模拟尽量纯Go、可注入随机seed、可重复测试。Eldmark adapter和minimal-zone分别验证接口。

## 6. Transport与协议

Transport v1是message/datagram oriented。最低能力为`ReadDatagram()`、`Send(addr, bytes)`、`Close`、`Stats`；取消语义由`Close`提供——Close必须唤醒阻塞中的读并让后续读返回ErrClosed（测试锁定），不引入ctx参数（ctx无法中断阻塞的UDP系统调用，只会伪装可取消性；决策记录见 architecture/DECISIONS.md DR-001）。若未来出现真实的多调用方取消需求，按§11以breaking变更引入ctx变体并提供迁移说明。接收buffer ownership明确，Send有界，不长时间阻塞actor。

默认标准库UDP实现用于v1透明基线。其他传输库可通过接口替换。候选需要核验Godot互通、可靠/不可靠消息类别、head-of-line blocking、MTU/分片、loss/拥塞、Windows/Linux构建、license和维护状态。

Protocol负责版本、长度、类型、序号和typed payload codec。解码拒绝错误长度、未知必需类型、NaN/Inf及超过最大datagram。游戏specific schema由adapter声明。

逻辑消息lane：

- input lane：tick/sequence窗口，冗余最近输入，过期丢弃；
- state lane：snapshot可被新状态覆盖，client忽略旧snapshot；
- event lane：有界重传/ACK和event ID去重，适合spawn/despawn/hit/death；
- control lane：认证、ready、leave、ping、server notice。

当前26字节header和1200字节上限是协议草案，必须由Godot/Go互通、真实payload、路径MTU测试后冻结。

## 7. Session认证和Nakama边界

TickFire不内置账号系统，定义AdmissionVerifier接口，由游戏注入实现。Eldmark Online用Nakama Go RPC签发短期ticket。

Ticket包含user/character、zone、protocol/build version、issuedAt/expiry、nonce和签名。密钥仅服务端保存。Zone验证签名/expiry/zone/protocol并防nonce replay后创建session。Nakama server key不可进入客户端。

runtime core只依赖AdmissionVerifier、Zone allocator/host config、PersistenceHook等接口。allocator/persistence可由Nakama adapter、开发静态配置或fake实现。

## 8. Replication与AOI

当前EntityRecords(recipient)是简单全量可见策略，不算AOI。

迭代顺序为：先保证full snapshot、spawn/despawn/event sequence正确；再增加VisibilityPolicy接口且默认all-visible；然后实现网格/区域AOI；验证visibility进入/离开时spawn/despawn和snapshot仅发可见实体；最后用同负载测bytes/client/tick p99。

AOI是可替换Zone策略。小型实例房可不启用，开放Zone通常需要。框架不强制一种空间划分。

## 9. Tick、容量与负载报告

- TickRate为配置，默认60；benchmark至少比较30/60Hz。
- 每Zone统计tick duration、scheduler lag、over-budget、queue drops/overwrites、per-client input和snapshot bytes。
- load client以本地60Hz发input，不能按30Hz snapshot节奏生成input。
- 报告区分完整窗口样本、低于时钟精度的zero samples、warmup和累计指标。若p99只按非零样本计算，必须明确称为non-zero conditional p99，不能称所有tick的真实p99。
- 测试单机多个Zone、多个client、NPC/攻击workload，记录硬件/GOMAXPROCS/Go版本。
- 不从本机bot结果推出生产容量保证。

## 10. 可靠性、安全和可运维性

- packet size、input rate、auth attempts和每个队列都有限界。
- Close transport必须唤醒reader并等待goroutine退出。
- 重复event ack/control消息幂等。
- Zone graceful drain停止新join、通知client、保存关键业务请求，然后shutdown。
- 日志不能打印ticket签名密钥或完整secret。
- API、codec、queue、actor lifecycle、game adapter错误各有测试。

## 11. 版本和兼容

- TickFire Go module使用SemVer和CHANGELOG。
- wire protocol单独版本化，handshake检查client/server兼容范围。
- breaking API变更提升major或提供迁移说明。
- Eldmark Online最终依赖TickFire明确tag，不以本地replace作为发布配置。
- golden wire vectors由Go和Godot测试共同锁定。

## 12. 测试分层

1. codec/unit：边界、畸形、版本、序号绕回。
2. scheduler/queue/session：并发安全和backpressure。
3. fake transport + fake game：actor Tick顺序、事件去重。
4. minimal-zone真实双client UDP。
5. Eldmark adapter移动/战斗/NPC E2E。
6. 网络扰动：RTT/jitter/loss/dup/reorder。
7. benchmark/load：报告完整窗口和时钟精度限制。
8. CI：Windows/Linux构建与unit test；race在支持C toolchain环境运行。

## 13. TickFire v1 完成标准

- Eldmark Online通过稳定TickFire API运行，不复制framework transport/actor/session代码。
- minimal-zone和至少第二个非Eldmark adapter各自实现Game contract并通过UDP E2E。
- lifecycle、错误语义、关闭流程、backpressure、重复事件、timeout都有测试。
- buffer ownership、阻塞/非阻塞语义、Tick顺序和错误分类写入文档。
- Windows/Linux可构建；CI跑go test和适用的race job。
- benchmark可在干净clone重跑，报告样本数/zero/分位数/queue/CPU/内存/流量。
- README有quickstart、example、协议、安全边界、扩展指南和非目标。
- 不宣称无缝大世界或任意AAA MMO；这些需要另建allocator/replication/persistence/operations能力。
