# TickFire

**Go Dedicated Zone Runtime for Multiplayer Action Games**

这是求职项目一，名称是 TickFire，目标是整理一个可复用的 Go 实时 Zone server 基础框架。仓库名 tickfire 与作品名配套，减少与通用 GoZone/ZoneFramework 项目重名的概率。

## 目标能力

- 可替换的实时传输接口和 packet codec。
- Zone lifecycle、每 Zone 固定 Tick/actor、session 与输入队列。
- authoritative 状态、snapshot/event builder 和客户端输入校验。
- rate limit、backpressure、heartbeat、disconnect/reconnect hooks。
- metrics、日志、测试客户端、网络扰动与负载测试。

框架从 Eldmark 实际迁移用例中抽取，优先避免过早抽象。不承诺无缝 MMO 分片、完整物理引擎、账号系统或商城。它针对 Zone 内高频权威模拟，不是全功能后端，不能笼统宣称比 Nakama 更强。

## 当前状态

尚未开始编码。先完成 eldmark-online 的端到端 Zone vertical slice，随后将稳定可复用部分抽取回本项目。之后单独增加 framework unit/integration tests 和一个最小示例 server。



