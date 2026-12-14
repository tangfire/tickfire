# Changelog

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
