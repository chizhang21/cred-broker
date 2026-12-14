# cred-broker

[English](README.md)

**让 Agent 使用 MCP 工具，无需把个人 API Key 交给它。**

cred-broker 为 MCP 工具管理个人 API Key。AI 网关验证 Agent 的 Gateway Key 后，向 cred-broker 查询本次调用有权使用哪把密钥，再将它注入发往上游的请求。

## 解决什么问题

小林和小周通过同一个 MCP 入口使用搜索工具。两人各有一把 Gateway Key，可以分别为同一个工具绑定自己的账号，使用各自的额度。

```mermaid
flowchart LR
    A[Agent] -->|Gateway Key| G[AI Gateway]
    G -->|个人 API Key| M[MCP 服务]
    G <-->|凭据授权检查| B[cred-broker]
    U[用户] -->|管理密钥和绑定| B
```

- **按工具选择账号。** 可以为 `query` 绑定工作账号，为 `fetch` 绑定个人账号，也可以让两个工具共用一把密钥。
- **自助管理密钥。** 用户在[管理页面](docs/self-service.md)添加、轮换、停用或删除密钥，无需修改 Agent 配置。
- **逐次审计授权。** 对需要个人密钥的工具，缺少绑定或审计写入失败时，网关会拒绝调用。

## 快速体验

默认的 `standalone` 模式供单人体验凭据管理，不转发工具调用，也不提供读取密钥明文的接口。要让 Agent 实际调用工具，请直接看[网关集成](#网关集成)。

准备好 Helm 3、kubectl 和 Linux amd64 的 Kubernetes 集群。内置 SQLite 保存元数据，密钥加密后存入文件，无需额外部署数据库或密钥服务。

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

## 网关集成

首版支持 [Agentgateway](examples/agentgateway/README.md)。请按[接入指南](docs/getting-started.md#1-prepare-the-platform--准备平台资源)单独部署 `mode=integrated` 实例，配置 OIDC 和 mTLS。集成模式也支持内置存储，PostgreSQL 和 OpenBao 可分别启用。

1. **管理员**登记网关和目标服务，将网关验证过的 Gateway Key 标识与用户关联。
2. **用户**登录管理页面，添加个人 API Key，选择需要使用这把密钥的工具并绑定。
3. **Agent** 只需配置网关的 MCP 地址和 Gateway Key。共用一把 Gateway Key 的客户端也会共用绑定。
