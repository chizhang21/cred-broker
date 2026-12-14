# 管理端与网关安全复核

2026-12-14，按 [身份与授权](decisions/0002-identity-and-authorization.md) 和 [独立发现](decisions/0004-dedicated-discovery.md) 复查代码及本地测试。以下路径未复现跨用户取密或错误回显密钥。

| 入口 | 检查内容 |
| --- | --- |
| [管理 API](../internal/management/isolation_test.go) | 用临时 SQLite 和模拟密钥库，验证普通用户不能登记 Key、修改他人调用或发现绑定、停用或删除他人凭据。个人资料不含明文或他人凭据。密钥库错误含测试密钥时，客户端只收到 503。 |
| 管理会话 | 轮换请求携带已知凭据 ID，变异请求体与旧标签页用户标识。其他用户、同名主体的其他签发方、过期和已注销会话均未写入密钥库。跨站或缺少写入保护头的注销请求被拒绝。 |
| [ExtMcp](../internal/agentgateway/isolation_test.go) | 模拟已验证的网关证书和登记结果。变异方法、请求体与跟踪头，核对身份、目标、发现与调用用途，以及查找和审计上下文的一致性。缺少可信 Key 标识或审计失败时，个人凭据不注入，错误不含内部诊断。 |
| [网关证书](../internal/agentgateway/server_test.go) | 用模拟 TLS 状态验证，仅接受已验证且恰有一个 URI SAN 的叶证书。缺少或存在多个 URI 时，即使中间证书含有登记的 URI 也拒绝。 |
| [SQLite 并发变更](../internal/broker/sqlite_test.go) | 暂停已选定密钥、尚未取密的检查，分别提交轮换、轮换后清理、停用、解除调用绑定、解除发现绑定及网关 Key 撤销。新检查按提交结果执行，在途请求遵循 [ADR-0003](decisions/0003-credential-storage.md) 的版本边界。 |

## 本地复验

竞态检测与两项短时模糊测试均通过。管理端语句覆盖率为 75.7%，网关适配器为 97.3%。登录发起和回调由 Dex 集成测试另行验证。两项模糊测试分别执行了 21,072 和 45,655 次输入。短时测试无法排除未覆盖的输入组合。

```sh
go test -race -cover ./internal/management ./internal/agentgateway
go test -run='^$' -fuzz='^FuzzCrossUserRotation$' -fuzztime=10s -parallel=2 ./internal/management
go test -run='^$' -fuzz='^FuzzGatewayIsolation$' -fuzztime=10s -parallel=2 ./internal/agentgateway
```

## 需要部署方确认

- 管理 API 允许登录用户在登记 Gateway Key 前为已知的 `Personal` 目标保存本人的密钥。使用凭据仍需有效的 Key 归属和绑定。请限制登录范围，监控存储用量。
- 经认证的网关可接触单次请求的明文，且控制 `keyId`、后端与工具名。请求 ID 和工具名进入审计，避免填入令牌。代理及追踪系统的脱敏需按[运维说明](operations.md)单独检查。
- 本次测试未执行真实 OIDC 登录、网关 mTLS 握手或上游转发。登录回调、证书和实际收包的集成验证范围见[验证记录](validation.md)。
