# cred-broker

[English](README.md)

cred-broker 让 AI 网关在调用 MCP 工具时自动注入用户的个人 API Key。Agent 只需持有 Gateway Key。

## 解决什么问题

小林和小周通过同一个 MCP 入口使用搜索工具。两人分别为这个工具绑定自己的 API Key，调用时各用各的账号和额度。以后更换密钥，也无需修改 Agent 配置。

## 怎么安装

准备好 Helm 3、kubectl 和 Linux amd64 的 Kubernetes 集群。

```sh
helm upgrade --install cred-broker https://github.com/chizhang21/cred-broker/releases/download/v0.1.0/cred-broker-0.1.0.tgz \
  -n cred-broker --create-namespace --wait
```

默认情况下，Pod 重建后数据会清空。需要保留数据时，首次安装加上 `--set persistence.enabled=true`。

## 怎么使用

第一条命令显示登录口令。运行第二条命令后，保持端口转发开启。

```sh
kubectl -n cred-broker exec deploy/cred-broker -c broker -- /cred-broker local-password
kubectl -n cred-broker port-forward svc/cred-broker-management 8443:8443
```

打开 [https://127.0.0.1:8443](https://127.0.0.1:8443)，使用刚才的口令登录。页面使用自签证书。为 `search` 添加测试密钥，选择 `local`，将 `query` 绑定到这把密钥。

默认的单用户模式可用于管理凭据，不会调用上游服务。要让 Agent 实际调用工具，请[接入 Agentgateway](docs/getting-started.md)，这是首版支持的 AI 网关。
