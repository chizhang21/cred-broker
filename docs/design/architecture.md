# cred-broker 架构与调用流程

[本地口令和 OIDC 登录](../decisions/0006-standalone.md)共用同一套网关检查。网关接入和密钥存储可分别配置。首个网关适配器实现 Agentgateway ExtMCP。

Agent 只带 Gateway Key 调用网关。网关验证成功后，将非秘密的逻辑标识 `keyId` 交给 cred-broker 决定是否允许使用某把 Tool Key。网关负责向上游发起请求。

```mermaid
flowchart TD
    A["Agent"] -->|Gateway Key| G["网关"]
    U["管理端"] -->|管理 API| B["cred-broker 服务"]
    G <-->|检查与注入| B
    G -->|Tool Key| T["可信上游 MCP"]
    B -->|管理端登录| I["本地口令或 OIDC"]
    B -->|绑定与审计| P[("SQLite 或 PostgreSQL")]
    B -->|SecretStore| V["加密文件或 OpenBao KV v2"]
```

新装默认使用 SQLite 和加密文件。Helm 默认将本地数据写入 Pod 的 `emptyDir`，需要跨 Pod 保留时设置 `persistence.enabled=true`。两项可独立切换为外部后端，已有数据需要单独迁移。见[存储决策](../decisions/0005-embedded-storage.md)。

## 管理面

Helm 默认向单个用户提供随机口令。管理端进程重启后口令和会话失效。多人安装使用外部 OIDC，复用标准客户端库，按配置接入受信任的 issuer，使用 [Discovery](https://openid.net/specs/openid-connect-discovery-1_0.html) 和[授权码流程配合 PKCE](https://www.rfc-editor.org/rfc/rfc9700.html#section-2.1.1)，校验签名、签发方、受众、有效期、`state` 和 `nonce`。OIDC 用户的密码由身份提供方管理。

### 登记网关的 Key

本地口令安装由管理员执行 [provision 和 revoke](../administration.md#本地登录) 为唯一用户登记和撤销标识，不会授予登录用户登记权限。

OIDC 安装使用[管理 API](../api.md)。网关管理方先确认归属，并在网关侧为该 Key 写入不可由调用者修改的 `keyId`。以下示例把网关 `demo-gateway` 的逻辑 Key `k_123` 登记给已有用户 `<用户 UUID>`。

```http
PUT /v1/gateways/demo-gateway/keys/k_123 HTTP/1.1
Content-Type: application/json
X-Cred-Broker: 1

{"ownerId":"<用户 UUID>"}
```

- 仅授权管理方可在指定网关范围登记。可手动调用，也可接入已有发钥流程。相同归属重复登记幂等，所有者冲突或重用已撤销标识时拒绝。
- 撤销用 `DELETE /v1/gateways/demo-gateway/keys/k_123` 停用关联。此操作只撤销个人凭据使用权，网关侧仍需撤销 Gateway Key。
- 两个接口均不接收 Gateway Key 明文或哈希。网关管理方无需拿到个人 Tool Key。

### 绑定个人凭据

用户通过[内置管理页面](../self-service.md)或自助 API 录入、查询元数据、轮换、停用或删除 Tool Key。批量操作对每个工具复用同一套归属和状态校验，事务内逐项审计。平台可提供选择用的工具名清单，Broker 不主动连接上游获取目录。用户从本人已登记的 Gateway Key 和个人凭据中选择，按目标和工具创建或解除绑定。服务端从登录会话确定用户身份。查询结果不返回密钥值。

例如，Alice 为 Firecrawl 保存工作和个人两把密钥。她把 `k_123` 的搜索工具绑定到工作密钥，抓取工具绑定到个人密钥。两个 Agent 共用 `k_123` 时，调用同一工具会使用同一把密钥。

Firecrawl 完整目录还需[单独的发现授权](integrations/firecrawl.md)。用户为同一 Key 和目标选择一把发现凭据，网关每次获取目录都重新请求授权。发现凭据只用于获取目录。

## 运行时

首个实现支持 HTTP Bearer 认证。目标、网关及登记权限由平台预置，见[启动配置](../administration.md)。

管理 API 和运行时检查使用独立的认证策略。网关经 mTLS 调用适配器。适配器只把经过验证的标识和调用上下文交给核心，不传入网关特有的协议对象。

| 输入 | 来源 |
| --- | --- |
| `gatewayId` | 已登记的网关连接身份 |
| `keyId` | 网关严格验证 Gateway Key 后得到的受控元数据 |
| `targetId` | 受信任的目标登记。由网关、后端作用域和目标名唯一确定，目标换址或改属时重新核对 |
| 请求用途 | 适配器从实际方法区分调用和发现。调用必须携带原始工具名 `operation`，发现不带工具名 |

目标由平台登记。用户不能通过请求选择上游地址、凭据引用、认证头或凭据模式。发现检查只允许明确启用的单目标 `Personal` 后端。下表说明工具调用的处理方式。

| 目标模式 | cred-broker 的行为 | 网关的行为 |
| --- | --- | --- |
| `None` | 已知且明确无需凭据，跳过个人绑定和密钥读取 | 仍检查工具访问权限，清除客户端上游认证头，不注入个人密钥 |
| `Personal` | 核对网关范围、Key 归属、唯一有效绑定和凭据状态。授权通过后按引用读取，返回本次调用的认证头覆盖指令 | 检查工具访问权限及最终注入结果，只向登记的目标发送本次调用所需的凭据 |
| 未登记或模式未知 | 拒绝 | 不转发 |

`Personal` 缺少标识、未登记、绑定缺失或冲突、读取失败、认证头无效时都拒绝调用。检查服务不可用时，经过该检查的请求均拒绝。不得自动切换为 `None` 或改用共享账号。

网关、cred-broker 和可信上游会接触 Tool Key。只使用加密链路和不会回显凭据的上游。网关不得跨调用复用个人认证头。运行时无需回调网关、修改 Kubernetes Secret 或重写网关配置。

## 审计

使用请求 ID 串联两侧记录。cred-broker 记录 Key 标识、用户、目标、操作、凭据 ID、使用决定和原因，网关记录最终授权、转发和上游结果。管理操作单独记录操作者和变更对象。日志、追踪和错误响应均排除密钥、令牌、完整请求头和工具参数。

[ADR-0001 · 服务边界](../decisions/0001-gateway-independent-credential-broker.md) · [ADR-0002 · 身份与授权](../decisions/0002-identity-and-authorization.md) · [ADR-0003 · 存储](../decisions/0003-credential-storage.md) · [ADR-0004 · 发现授权](../decisions/0004-dedicated-discovery.md) · [ADR-0005 · 内置存储](../decisions/0005-embedded-storage.md) · [Agentgateway 接入](integrations/agentgateway.md)

### 审计提交与请求取消

SQLite 的运行时审计会合并同时等待数据库的检查。每个请求单独记录决定，等待整批写入完成才允许取用凭据。超时或写入不完整均拒绝返回密钥。写入开始后取消可能留下允许决定，实际是否转发仍以网关记录为准。详见[运行时与审计](../api.md#运行时与审计)。
