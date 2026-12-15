# cred-broker 接入 Agentgateway

Agentgateway v1.7.0 已在 OKD 独立命名空间通过模拟上游的端到端测试。生产上游与存量会话迁移仍需单独验证。参见[验证记录](../../validation.md)与[测试资源](../../../integration/testdata/okd.yaml)。

## 适用范围

支持无个人密钥初始化、按每次 HTTP 请求独立验证身份的 MCP 目标。若上游在初始化时绑定身份，或网关不得接触明文密钥，需重新评审会话代理方案。

| 场景 | 请求阶段检查 |
| --- | --- |
| 匿名发现已满足需要 | 仅检查 `tools/call`，保留网关原有发现流程 |
| 完整发现需要个人密钥 | 使用[专用单目标入口](firecrawl.md)，分别检查 `tools/list` 和 `tools/call` |

v1.7.0 对聚合发现的一次认证头修改会发送到所有选中的目标，禁止在混合 backend 的 `tools/list` 中注入个人密钥。平台须保证实际路由和目标登记一致。Broker 无法通过单页请求判断网关配置是否完整。

## Gateway Key 登记

Agentgateway 的 [Kubernetes API Key 认证](https://agentgateway.dev/docs/kubernetes/latest/documentation/security/extauth/apikey/)从已配置的凭据源读取 Key。v1.7.0 的 [APIKeyAuthentication](https://github.com/agentgateway/agentgateway/blob/v1.7.0/controller/api/v1alpha1/agentgateway/agentgateway_policy_types.go#L1426-L1543) 和[控制器处理逻辑](https://github.com/agentgateway/agentgateway/blob/v1.7.0/controller/pkg/agentgateway/plugins/traffic_plugin.go#L950-L1075)中未找到建钥通知 Hook。请求阶段的 Guardrails 处理运行时请求，无法代替建钥通知。

1. 网关侧继续负责发钥。发钥方在现有凭据条目的 `metadata` 加入 `keyId`，例如 `{"keyId":"k_123"}`。这是本项目约定的字段。Secret 条目名不会自动成为 `apiKey.keyId`。已有含用户组等字段的条目应保留原元数据。
2. 本地口令使用[平台命令](../../administration.md#本地登录)登记已核实的 Key 标识。OIDC 安装由受信任的管理方调用[登记 API](../architecture.md)，只提交网关标识、逻辑 Key 标识和所有者。先支持手动调用，日后可由发钥方在同一流程调用，无需让 cred-broker 监听或读取网关 Secret。
3. 严格认证后，网关将 [API Key 的元数据](https://github.com/agentgateway/agentgateway/blob/v1.7.0/crates/agentgateway/src/http/apikey.rs#L377-L390)用于 CEL。远程处理器的 `metadata` 将 `keyId` 映射到 `apiKey.keyId`。缺少该字段时，个人凭据请求拒绝，禁止使用客户端 Header 补齐。

## 网关与适配器的约定

入站启用 `apiKeyAuthentication` 的 `Strict` 模式。配置 [MCP Guardrails 远程处理器](https://github.com/agentgateway/agentgateway/blob/v1.7.0/controller/api/v1alpha1/agentgateway/agentgateway_policy_types.go#L2466-L2555)，按上表选择方法的 `Request` 阶段，使用 `FailClosed`。网关通过 mTLS 调用 [ExtMcp.CheckRequest](https://github.com/agentgateway/agentgateway/blob/v1.7.0/crates/protos/proto/ext_mcp.proto#L12-L58)。

| 输入 | 处理方式 |
| --- | --- |
| 连接身份 | 用网关工作负载身份确定 `gatewayId` 和允许访问的范围。拒绝未登记的调用方 |
| `metadata_context` | 从认证后的 API Key 元数据取得 `keyId`。从受控配置取得 backend 作用域。禁止引用客户端自报的用户头 |
| `service_names` | 要求恰好一个目标名。按网关、backend 作用域和目标名映射为已登记的 `targetId` |
| `method` 与 `mcp_request` | `tools/call` 解析 JSON-RPC `params` 中的 `name`。网关已[拆分目标前缀](https://github.com/agentgateway/agentgateway/blob/v1.7.0/crates/agentgateway/src/mcp/session.rs#L620-L661)，用原始工具名匹配操作。`tools/list` 不使用请求体，单独检查发现绑定 |

配置非空的请求头白名单，仅向检查服务转发必要字段。空白名单[默认会转发所有头](https://github.com/agentgateway/agentgateway/blob/v1.7.0/crates/agentgateway/src/mcp/guardrails/mod.rs#L185-L209)。排除 Gateway Key、Cookie 和上游认证头。白名单只过滤 HTTP 头，适配器依然会收到完整工具参数。禁止记录原始载荷，仅向核心传递决策所需字段。

| 决策 | 返回给网关 |
| --- | --- |
| 允许使用个人凭据 | `pass` 和 `header_mutation.set`，仅覆盖目标指定的一项认证头 |
| 明确登记为 `None` | `pass`，不注入个人凭据 |
| 拒绝 | `error` 和不含敏感信息的原因 |

[请求阶段处理器在 MCP 资源授权前执行](https://agentgateway.dev/docs/kubernetes/latest/documentation/mcp/guardrails/processors/)。cred-broker 必须先完成凭据使用授权，再读密钥。网关仍须执行工具访问授权。凭据获准使用不代表工具已执行。

## 注入失败时如何阻止转发

`FailClosed` 处理检查服务不可用和协议错误。v1.7.0 接受[未携带注入指令的 pass](https://github.com/agentgateway/agentgateway/blob/v1.7.0/crates/agentgateway/src/mcp/guardrails/client.rs#L86-L95)，还会[跳过非法 Header](https://github.com/agentgateway/agentgateway/blob/v1.7.0/crates/agentgateway/src/mcp/guardrails/client.rs#L144-L176)。因此需要分别验证以下三个环节。

1. **入站认证后**，网关清除客户端携带的上游认证头及其重复值。测试配置清除 `Authorization`、`X-Api-Key`、`X-Firecrawl-API-Key` 和 `Cookie`。检查服务的请求头白名单无法替代此步骤。
2. **返回决定前**，适配器校验目标、Header 名、认证格式和非空值。个人凭据模式下无法构造有效指令就返回拒绝。
3. **转发前**，网关按受控目标配置判断是否要求个人认证头。对 `Personal` 检查指定头唯一、非空且格式正确，禁止后续处理器改写目标、操作或认证头。不得根据空的 `pass` 推断目标无需凭据。

已验证的策略按[处理器顺序](https://github.com/agentgateway/agentgateway/blob/v1.7.0/crates/agentgateway/src/mcp/guardrails/mod.rs#L375-L401)先调用远程处理器，后执行 CEL。下面是测试中使用的拒绝条件。目标名由平台维护，必须与登记表一致。

```cel
!( (mcp.tool.target == 'private' && 'authorization' in request.headers &&
    size(request.headers.raw()['authorization']) == 1 &&
    request.headers['authorization'].matches('^Bearer [a-zA-Z0-9._~+/-]+=*$')) ||
   (mcp.tool.target == 'public' && !('authorization' in request.headers)) )
```

远程处理器只允许传入 `x-request-id`。测试对检查服务另配 1 秒请求超时、客户端证书和服务端 CA。对照[验收策略](../../../integration/testdata/okd.yaml)中的 `inbound`、`check` 和 `transport`。清除入站认证头、非空白名单、超时和注入后的检查均需保留。

**后续 backend 策略仍能覆盖认证头。** 本地验证中，静态认证覆盖了已通过 CEL 校验的个人认证，热更新后旧会话也仍使用静态值。若无法排除后续覆盖或使旧会话失效，暂不对该目标启用个人凭据。

专用发现入口的远程检查和后置 CEL 都要覆盖两种方法。参考[OKD 测试清单](../../../integration/testdata/okd.yaml)中的 `discovery` 策略，`metadata.backend` 固定为登记值。列表没有单个工具名，不能用 `mcp.tool.target` 判断发现权限。

## 从静态凭据迁移

1. 按目标盘点现有认证头、静态 `auth.secretRef` 和后续变换。在同一聚合 backend 内明确区分 `None` 和 `Personal`。仍由网关管理共享凭据的目标应留在本次接入范围之外，必要时分开路由。
2. 暂停待迁移目标的新调用，排空在途请求，结束或隔离旧会话。v1.7.0 [复用会话时保留上游对象](https://github.com/agentgateway/agentgateway/blob/v1.7.0/crates/agentgateway/src/mcp/handler.rs#L379-L389)，[上游客户端保存创建时的策略](https://github.com/agentgateway/agentgateway/blob/v1.7.0/crates/agentgateway/src/mcp/upstream/client.rs#L27-L72)。需要验证旧会话不会继续使用静态认证。
3. 移除冲突的静态认证，启用检查与注入。若通过替换 Pod 重建会话，等待全部旧 Pod 删除，核对新 Pod UID 和策略状态。仅看到 Deployment 滚动更新完成不足以确认旧进程退出。
4. 用两个测试身份分别验证新会话、更新前建立的会话和恢复的会话。检查发现与调用最终使用的身份。明确拒绝的请求应无上游收包，成功的请求只能携带当次身份的已授权凭据。见 [OKD 演练记录](../../validation.md#迁移结论)。
5. 确认共享入口不再为迁移用户提供该目标后恢复流量。验证失败时保持目标停用，禁止自动回退到共享账号。

## 验收

用模拟上游记录实际收到的 `tools/call`，仅使用测试标记。检查失败时统计工具调用次数，初始化和发现请求单独统计。

| 场景 | 预期结果 |
| --- | --- |
| 自报 Key 标识、缺少受信任标识、已撤销 Key | 客户端无法改变所属绑定。缺少可信标识或关联已停用时，个人工具调用被拒绝 |
| 两名用户并发调用，客户端自带重复认证头 | 每次调用只携带该用户的一个正确值。响应、日志和追踪不含密钥或完整参数 |
| `None`、`Personal`、未登记目标同时存在 | 分别验证无个人头、唯一有效头、拒绝。缺失绑定不能改变目标模式 |
| 个人目标收到空 `pass`、非法头、认证头被移除、检查超时 | 对应工具调用均未到达上游 |
| 不同 backend 存在同名目标 | 均解析到各自登记的目标，不会混用凭据 |
| 迁移前的会话、恢复的会话和新会话 | 旧会话失效或经验证已重建，任何调用都不会再使用静态密钥 |
| 凭据检查通过，随后网关拒绝工具访问 | 上游未收到工具调用，凭据决策和网关拒绝可通过请求 ID 关联 |

[返回架构设计](../architecture.md) · [ADR-0001](../../decisions/0001-gateway-independent-credential-broker.md)
