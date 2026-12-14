# TickFire: Go Dedicated Zone Runtime

求职项目一。可复用的 Go 专用 Zone server 运行时，面向高频实时动作游戏的权威模拟职责：
UDP transport、版本化二进制协议、单写者 Zone actor、固定 Tick、有界输入队列、快照/可靠事件、
metrics 与测试工具。账号、匹配、社交、存档不在此框架内——那是 Nakama 的职责
（见 FRAMEWORK_CHOICES.md）。

代码从 Eldmark Online（项目二）的真实移动/攻击链路中抽取，通过两个独立使用者验证接口：
`examples/minimal-zone`（本仓库示例）与 `eldmark-online/go-zone-server`（Eldmark 玩法适配）。

## 构建与测试

```bash
go build ./...
go test ./...            # protocol/zone 单测 + netsim 扰动 + minimal-zone UDP 端到端
go test -run TestMinimalZoneTwoClients -v ./examples/minimal-zone/
go test -run TestMinimalZoneImpaired -v ./examples/minimal-zone/   # 80ms RTT ±15ms 抖动 5% 丢包 3% 重复
```

## 运行示例

```bash
go run ./examples/minimal-zone -addr 127.0.0.1:24702 -zone minimal
# 另开终端取票验证（示例使用 dev:<name> 形式的开发票据）：
# 客户端以 CLIENT_AUTH(ticket="dev:Ana") 入区；协议见 go-zone-server 与根目录 PROTOCOL.md
```

## 结构

| 包 | 职责 |
|---|---|
| `transport/` | Datagram transport 接口 + 标准库 UDP 实现（含收发计数） |
| `protocol/` | 26 字节小端 header、AUTH/WELCOME/INPUT/SNAPSHOT/EVENT/READY/LEAVE/PING 编解码、畸形输入拒绝、黄金向量测试 |
| `zone/` | 单写者 actor（固定 Tick 顺序：控制→输入→模拟→事件→快照→重传→清理）、有界输入队列（窗口/去重/替代）、latest-wins 邮箱、有界追赶调度器、per-session 事件重传+ack、metrics（tick 分位数、时钟粒度样本单列） |
| `zone.Game` | 游戏适配接口（Join/Leave/Step/DrainEvents/OwnState/EntityRecords）；`zone.TicketVerifier` 为进区票据验签接口 |
| `testkit/netsim` | 传输扰动包装器：可复现的延迟（RTT/2 ± 抖动）、丢包、重复（固定种子），双方向计数供测试断言 |
| `examples/minimal-zone` | 第二个使用者：移动圆点示例 + 双客户端真实 UDP 验收测试（含扰动链路） |

## 职责边界（诚实声明）

- 只在「Zone 内高频权威模拟」这一职责上针对动作游戏设计；不宣称整体优于 Nakama，
  也不宣称未经同机同玩法 benchmark 验证的性能优势。
- 不含账号/匹配/社交/存档、AOI 兴趣管理、无缝大世界切区、物理引擎。
- 可靠事件用「有界重传 + ack」，不实现通用可靠 UDP/拥塞控制/加密。
- 空载 tick 工作时长可能低于主机时钟粒度（本机约 0.1–1ms），metrics 以
  `tick_zero_samples` 单列，percentile 只统计非零样本。

## 来源

- 设计与实现源自本工作区 Eldmark 迁移项目（eldmark-original 上游为 MIT/自有许可，见其 LICENSE）。
- 协议布局遵循 IMPLEMENTATION_BLUEPRINT.md B4；接口边界遵循 B5。

## V1 架构与开发路线

- docs/ARCHITECTURE_V1.md 定义 TickFire v1 的模块职责、Tick 顺序、Game adapter、网络、AOI、可靠性和验收标准。
- docs/DEVELOPMENT_BLUEPRINT.md 提供代码目录、实现顺序、消息协议草案与测试步骤。
- v1 工作从分支 1/framework-audit 开始，先审计现状并生成差距清单，再实现缺项。

