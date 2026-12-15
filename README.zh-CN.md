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

## 快速体验

默认的 `standalone` 模式供单人体验凭据管理，不转发工具调用，也不提供读取密钥明文的接口。要让 Agent 实际调用工具，请直接看[接入 Agentgateway](#接入-agentgateway)。

使用 Helm 3 和 kubectl 在 Linux amd64 的 Kubernetes 集群上安装 [v0.1.0](https://github.com/chizhang21/cred-broker/releases/tag/v0.1.0)。内置 SQLite 保存元数据，密钥加密后存入文件，无需额外部署数据库或密钥服务。

```sh
helm upgrade --install cred-broker https://github.com/chizhang21/cred-broker/releases/download/v0.1.0/cred-broker-0.1.0.tgz \
  -n cred-broker --create-namespace --wait
```

默认情况下，Pod 重建后数据会清空。需要保留数据时，首次安装加上 `--set persistence.enabled=true`。

第一条命令显示登录口令。运行第二条命令后，保持端口转发开启。

```sh
kubectl -n cred-broker exec deploy/cred-broker -c broker -- /cred-broker local-password
kubectl -n cred-broker port-forward svc/cred-broker-management 8443:8443
```

打开 [https://127.0.0.1:8443](https://127.0.0.1:8443)，使用刚才的口令登录。页面使用自签证书。为 `search` 添加测试密钥，选择 `local`，将 `query` 绑定到这把密钥。轮换后应看到凭据版本变为 2，原绑定仍然保留。

## 接入 Agentgateway

以 Kubernetes 上的 [Agentgateway v1.7.0 和一个 MCP 搜索服务](examples/agentgateway/README.md)为例。先[单独安装 `mode=integrated` 的 cred-broker](docs/getting-started.md#1-prepare-the-platform--准备平台资源)，用户通过 OIDC 登录，网关通过 mTLS 请求凭据检查。

1. **签发 Gateway Key。** 网关管理员给小林签发一把 Gateway Key，在 `gateway-keys` Secret 中显式设置 `metadata.keyId`。`k_123` 是这把 Key 在网关内的唯一标识，无需保密，也不能用来认证。

   ```yaml
   stringData:
     client1: '{"key":"<GATEWAY_KEY>","metadata":{"keyId":"k_123"}}'
   ```

2. **接入网关。** 应用 [Agentgateway 策略](examples/agentgateway/policies.yaml)，在 cred-broker [登记网关和目标服务](examples/agentgateway/README.md#2-bootstrap-a-registrar)。入站策略验证并移除 Gateway Key。每次 `tools/call` 时，MCP Guardrails 将认证得到的 `apiKey.keyId` 传给 cred-broker。
3. **登记归属。** 小林登录后将 cred-broker 用户 ID 告知发钥方。发钥方核实后调用 [`PUT /v1/gateways/demo-gateway/keys/k_123`](examples/agentgateway/README.md#3-register-and-bind-one-key)，请求体只需 `{"ownerId":"<userId>"}`，两把密钥都不用提交。
4. **绑定工具。** 小林在[管理页面](docs/self-service.md)为 `search` 保存个人 API Key，选择网关 `demo-gateway`、标识 `k_123` 和工具 `query`，绑定到这把个人密钥。共用一把 Gateway Key 的 Agent 也会共用绑定。

Agent 只需配置网关 MCP 地址和 Gateway Key。授权通过后，网关用小林的个人 API Key 调用搜索服务。

```text
Agent        → Agentgateway   Authorization: Bearer <GATEWAY_KEY>
Agentgateway → MCP 服务       Authorization: Bearer <PERSONAL_API_KEY>
```

调用 `query`，确认搜索服务使用了小林的测试账号。解绑 `query` 后重试，网关应拒绝调用，上游收不到这次请求。
