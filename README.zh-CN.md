# cred-broker

[English](README.md)

**让 Agent 使用 MCP 工具，无需把个人 API Key 交给它。**

cred-broker 为 MCP 工具管理个人 API Key。AI 网关验证 Agent 的 Gateway Key 后，向 cred-broker 查询本次调用有权使用哪把密钥，再将它注入发往上游的请求。

## 解决什么问题

小林和小周通过同一个 MCP 入口使用搜索工具。两人各有一把 Gateway Key，可以分别为同一个工具绑定自己的账号，使用各自的额度。

```mermaid
flowchart LR
    A[Agent] -->|① Gateway Key| G[AI Gateway]
    G -->|④ 个人 API Key| M[MCP 服务]
    G -->|② keyId、目标、工具| B[cred-broker]
    B -->|③ 认证头或拒绝| G
    U[用户] -.->|预先绑定密钥| B
```

- **按工具选择账号。** 可以为 `query` 绑定工作账号，为 `fetch` 绑定个人账号，也可以让两个工具共用一把密钥。
- **自助管理密钥。** 用户在[管理页面](docs/self-service.md)添加、轮换、停用或删除密钥，无需修改 Agent 配置。
- **逐次审计授权。** 对需要个人密钥的工具，缺少绑定或审计写入失败时，网关会拒绝调用。

## 安装

使用 Helm 3 在 Linux amd64 节点的 Kubernetes 集群上安装 [v0.1.1](https://github.com/chizhang21/cred-broker/releases/tag/v0.1.1)。默认使用本地口令、SQLite 和加密文件，无需外部数据库、密钥服务或身份提供方。

```sh
helm upgrade --install cred-broker https://github.com/chizhang21/cred-broker/releases/download/v0.1.1/cred-broker-0.1.1.tgz \
  -n cred-broker --create-namespace --wait
```

全部配置请参考 [完整 values 示例](examples/full/values.yaml)。默认情况下，Pod 替换后本地数据会清空。需要保留凭据时，请在首次安装时[开启持久化](charts/cred-broker/README.md#开启持久化)。

## 接入 Agentgateway

下面用 [Agentgateway v1.7.0 和一个 MCP 搜索服务](examples/agentgateway/README.md)接入刚安装的 cred-broker。网关验证 Agent 的身份并转发调用，cred-broker 为每次调用选择个人密钥。

1. **签发 Gateway Key。** 网关管理员给小林签发一把 Gateway Key，在网关的 Secret 中设置唯一的 `metadata.keyId`。`k_123` 是这把 Key 在网关内的标识，不能用来认证。

   ```yaml
   stringData:
     client1: '{"key":"<GATEWAY_KEY>","metadata":{"keyId":"k_123"}}'
   ```

2. **连接网关。** [配置双向 TLS 并应用网关策略](examples/agentgateway/README.md#1-configure-the-gateway)。Agentgateway 验证并移除 Gateway Key，每次 `tools/call` 时将认证得到的 `apiKey.keyId` 传给 cred-broker。
3. **登记归属。** 管理员为本地用户[登记网关、目标和 Key 标识](examples/agentgateway/README.md#2-register-the-key)。[多人使用 OIDC 登录时](docs/getting-started.md#oidc)，发钥方将每个标识登记给对应的用户 ID。登记不需要提交任何密钥明文。
4. **绑定工具。** 小林[登录管理页面](docs/getting-started.md#local-login)，为 `search-api` 保存个人 API Key，选择 `demo-gateway`、`k_123` 和工具 `query`，绑定到这把密钥。共用一把 Gateway Key 的 Agent 也会共用绑定。

Agent 只需配置网关 MCP 地址和 Gateway Key。授权通过后，网关用小林的个人 API Key 调用搜索服务。

```text
Agent        → Agentgateway   Authorization: Bearer <GATEWAY_KEY>
Agentgateway → MCP 服务       Authorization: Bearer <PERSONAL_API_KEY>
```

调用 `query`，确认搜索服务使用了小林的测试账号。解绑 `query` 后重试，网关应拒绝调用，上游收不到这次请求。
