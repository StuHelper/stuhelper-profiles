# 工程约定

更新日期：2026-12-09。

遵循 [StuHelper 根仓工程约定](https://github.com/StuHelper/stuhelper/blob/develop/AGENTS.md)。本模块维护用户公开资料（昵称、头像引用、简介、公开主页 ID、展示偏好）、群名片用途许可与业务账号注销流转，独占 `profiles` PostgreSQL 18 schema。

## 专属边界与约束

- 代码按 `httpapi/ → 模块根包 Service → postgres/` 单向分层；数据层使用 `pgx/v5` + `sqlc` 与标准迁移工具，档案修订、幂等回执、审计与平台标准 Outbox 同事务提交。
- 学校事实、头像媒体、QQ 资料采用与跨模块注销清理一律通过各模块公开端口协作，禁止跨 schema 查表；注销冷静期（如默认 7 天）与筛查规则纳入动态配置中心，严禁硬编码。
- 本人资料更新严格校验乐观锁 `revision` 与 `Idempotency-Key`；公开主页与头像读接口在实时鉴权后支持 `private, no-cache` + 强 `ETag` 协商；信息查询与目录搜索按调用方实时授权范围过滤。
- 改接口先改 `contracts/profiles.openapi.json`，执行 `make generate` 生成服务端代码并同步 `@stuhelper/sdk`。

## 本地验证

- 正式检查设置 `GOWORK=off`；使用独立运行/迁移身份与合成资料运行 `make setup && bash scripts/check-with-postgres.sh`，并在 [module.yaml](module.yaml) 的 `scenario_tests` 登记真实测试函数名。
