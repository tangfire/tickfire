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
