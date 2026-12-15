# 管理 API 与运行时协议

## 登录

Helm 默认单用户模式仅支持 `POST /login`，请求头包含 `Content-Type: application/json` 和 `X-Cred-Broker: 1`，请求体为 `{"password":"<当前本地口令>"}`。成功返回 204 和安全会话 Cookie，错误口令返回 401。会话最长一小时，服务重新启动时失效。单用户登录不授予登记权限。平台通过[本地命令](administration.md#本地登录)登记和撤销网关 Key。两种登录方式共用 ExtMCP 监听器。管理 API 不返回第三方密钥。

使用 OIDC 时，浏览器访问 `GET /login` 后通过外部 OIDC 授权码流程和 PKCE 登录。`GET /callback` 校验 state、签名、签发方、受众、时效和 nonce，按 `(iss, sub)` 确定用户，设置 Secure、HttpOnly、SameSite=Lax 的会话 Cookie，跳转到 `/v1/me`。会话最晚一小时过期，且不晚于 ID Token 到期。数据库仅保存会话标识摘要。

OIDC [自助页面](self-service.md)使用 `GET /login?ui=1`，登录成功后固定返回 `/`。原有 `GET /login` 的回跳保持不变。静态页面可以在登录前加载，个人数据必须持有效会话获取。

管理请求携带会话 Cookie。所有写请求均须带 `X-Cred-Broker: 1`。网页额外发送 `X-Cred-Broker-User`，值为加载页面时的用户 ID。与当前会话不符时返回 409，避免其他标签页切换账号后误提交。此头不能用于选择身份。请求体为单个 JSON 对象，批量接口上限 32 KiB，其他接口上限 16 KiB。所有者由登录状态确定。返回 400 表示输入不合法，401 表示无有效会话，403 表示无权限或请求来源受限，409 表示归属、版本或状态冲突，503 表示服务依赖出错。

## 操作

| 方法和路径 | 请求体与结果 |
| --- | --- |
| `GET /v1/me` | 200，包含 `userId`、`keys`、`targets`、`credentials`、`bindings` 和 `discoveryBindings`。只返回本人可见的元数据 |
| `PUT /v1/gateways/{gateway}/keys/{key}` | 登记方提交 `{"ownerId":"<userId>"}`，同归属幂等，204 |
| `DELETE /v1/gateways/{gateway}/keys/{key}` | 登记方停用关联，204。该逻辑标识不可复用，网关侧另行撤销 |
| `POST /v1/credentials` | `{"targetId":"search","name":"work","value":"<token>"}`，201 返回 `credentialId` 和初始 `version: 1` |
| `PUT /v1/bindings/{gateway}/{key}/{target}/{operation}` | `{"credentialId":"<credentialId>"}`，204。重复写入替换该工具的绑定 |
| `DELETE /v1/bindings/{gateway}/{key}/{target}/{operation}` | 解除本人的绑定，204 |
| `PUT /v1/bindings/{gateway}/{key}/{target}` | `{"credentialId":"<凭据 UUID>","operations":["query","fetch"]}`，批量新增或替换所选工具，204 |
| `DELETE /v1/bindings/{gateway}/{key}/{target}` | `{"operations":["query","fetch"]}`，批量解除所选绑定，204 |
| `PUT /v1/discovery-bindings/{gateway}/{key}/{target}` | `{"credentialId":"<credentialId>"}`，204。新增或替换本人在该目标上的发现绑定 |
| `DELETE /v1/discovery-bindings/{gateway}/{key}/{target}` | 解除本人发现绑定，204。保留各工具的调用绑定 |
| `POST /v1/credentials/{id}/rotate` | `{"version":1,"value":"<new-token>"}`，按当前版本更新，204。冲突时重新查询版本 |
| `POST /v1/credentials/{id}/disable` | 停用，204。后续新授权立即拒绝 |
| `DELETE /v1/credentials/{id}` | 停用后解除绑定并异步销毁，202。通过 `GET /v1/me` 查看 `deleting` 或 `destroyed` |
| `POST /logout` | 清除当前管理会话，204。网关调用权限独立管理 |

首次登记时，用户先登录取得 `userId`。发钥方核实归属后登记网关侧受控的 `keyId`。用户只提交裸的 Bearer token，长度上限 4096 字节，不含 `Bearer ` 前缀。工具名使用网关拆除聚合前缀后的原始名称。例如 `search-server_echo` 对应目标 `search`、操作 `echo`。同一用户可以为另一项操作绑定第二份凭据。

## 工具选择与批量操作

`GET /v1/me` 中的 `targets[].operations` 来自平台配置，只随本人可见目标返回，默认是空数组。目录供页面选择，不能授予调用权限。支持输入未列出的工具。只传原始工具名，不能用通配符表示整个目录。

每批限定一个网关、Key 和目标，包含 1 至 100 个互不重复的非空白名称，每个最多 256 字节，区分大小写，禁止换行和 NUL。总长度按 JSON 编码后的字节数计算。批量解绑同样需要 JSON 请求体，入口代理需保留 DELETE 请求体。

一批变更及每个工具的审计事件在同一事务提交。解绑时任意一项不存在、用户归属错误或状态冲突都会返回 409 并回滚。数据库或审计错误也不会部分提交。其他工具和发现绑定保持原样。网络中断时先查询 `/v1/me` 确认结果。

## 发现绑定

`GET /v1/me` 中的 `targets[].discoveryEnabled` 表示平台已启用个人发现且此后端只登记了一个目标。`discoveryBindings` 每项包含 `gatewayId`、`keyId`、`targetId` 和 `credentialId`。以下两个请求可分别选择不同的凭据。请求均沿用管理会话和写入保护头。

```http
PUT /v1/discovery-bindings/demo-gateway/k_123/fc HTTP/1.1
Content-Type: application/json
X-Cred-Broker: 1

{"credentialId":"<本人在 fc 上的发现凭据 ID>"}
```

```http
PUT /v1/bindings/demo-gateway/k_123/fc/firecrawl_credit_usage HTTP/1.1
Content-Type: application/json
X-Cred-Broker: 1

{"credentialId":"<本人在 fc 上的额度查询凭据 ID>"}
```

停用凭据、撤销 Key、关闭个人发现或登记第二个同后端目标，会使后续发现授权失败。已有绑定仍可查询和解除，重新启用前应复核。删除凭据会同时解除引用该凭据的两类绑定。仅解除发现绑定时，客户端仍可能按已知名称调用有独立授权的工具。

## 运行时与审计

[ExtMcp.CheckRequest](https://github.com/agentgateway/agentgateway/blob/v1.7.0/crates/protos/proto/ext_mcp.proto) 只接受已验证客户端证书的网关。按唯一 URI SAN 查网关，再用 `metadata_context.backend` 和唯一的 `service_names` 确定目标。每次检查使用 `metadata_context.keyId`。`tools/call` 额外匹配 `mcp_request.name`，`tools/list` 每页单独查发现绑定，忽略参数中的工具名和自报身份。只允许可选的单个 `x-request-id`，仅用于审计关联。缺失时 Broker 自行生成 ID，需在网关侧另配同一请求 ID 的传播和记录才能跨系统检索。

`Personal` 目标需要有效归属、唯一绑定和可读版本。通过时返回仅有一项 `authorization` 的 `header_mutation.set`。`None` 只允许明确登记的工具调用且跳过取密。发现检查仅允许已启用的 `Personal` 目标。拒绝时返回通用错误。网关还需独立核验注入结果和工具权限。

元数据库的 `events` 记录成功提交的管理变更和进入核心后的凭据使用决定。发现绑定、解绑和检查的 `action` 分别为 `bind_discovery`、`unbind_discovery` 和 `check_discovery`，`operation` 留空。工具调用仍记为 `check` 并带工具名。网关保留最终工具授权及转发结果。认证失败、格式错误等在进入核心前拒绝的请求没有凭据决定记录。

SQLite 在等待数据库连接时会将并发的授权审计合并为一条多行写入，每批最多 64 条。每次调用分别记录请求 ID 和决定。等待时取消的请求在组装写入前排除。已开始写入后发生超时，数据库可能保留允许记录，调用方仍收到拒绝。只有写入成功并且请求仍有效时，Broker 才向网关返回凭据。网关是否转发和上游是否执行需另查网关日志。

每次写入使用服务生成的新引用。文件库为每版写入一份独立密文，OpenBao 使用新路径的 KV v2 版本 1。业务版本号独立递增。新写入先登记为清理候选，发布引用和更新清理状态在同一数据库事务内完成。清理任务每 15 秒执行，已替换的引用可立即清理，未发布的候选保留一小时再核对。销毁失败会稍后重试。已发布版本只有在确认销毁后才从队列移除。[OpenBao KV v2 销毁语义](https://openbao.org/docs/commands/kv/destroy/)

## 健康检查

管理端 HTTPS 提供两个无需登录的检查路径，均不返回依赖详情。`GET /livez` 在进程能响应时返回 204。`GET /readyz` 检查数据库连接，以及文件库的主密钥与库标识或 OpenBao 的限定路径元数据访问。SQLite 还检查数据库文件写权限和卷可用空间。成功返回 204，失败返回 503。具体范围与换令牌步骤见[部署与恢复](operations.md)。
