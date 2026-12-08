# 工程约定

更新日期：2026-12-09。

遵循 [StuHelper 根仓工程约定](https://github.com/StuHelper/stuhelper/blob/develop/AGENTS.md)。本模块维护用户公开资料（昵称、头像引用、个人简介、公开主页 ID、展示开关）、群名片公开许可与业务账号注销流程，独占 `profiles` PostgreSQL 18 schema。

## 职责与技术约束

- 代码按 `httpapi/ → 根包 Service → postgres/` 单向调用；数据层使用 `pgx/v5` + `sqlc` 与统一迁移工具，资料修订、幂等回执、审计记录与 `stuhelper-platform` 公共 Outbox 在同一数据库事务内提交。
- 学校信息、头像文件、QQ 资料同步与跨模块注销清理均通过各模块公开接口协作，禁止跨 schema 直接查表；注销冷静期（默认 7 天）和资料筛查规则由后台配置中心管理，不在代码中写死。
- 修改个人资料须校验乐观锁 `revision` 与 `Idempotency-Key`；公开主页读接口在实时鉴权后返回 `private, no-cache` 与强 `ETag`；后台信息查询按管理员当前权限范围过滤结果。
- 修改接口时先改 `contracts/profiles.openapi.json`，执行 `make generate` 生成服务端代码并同步更新 `@stuhelper/sdk`。

## 本地验证

- 正式检查设置 `GOWORK=off`；使用独立运行/迁移账号与合成资料运行 `make setup && bash scripts/check-with-postgres.sh`，并在 [module.yaml](module.yaml) 的 `scenario_tests` 登记真实测试函数名。
