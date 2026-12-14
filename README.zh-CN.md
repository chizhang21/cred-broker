# cred-broker

**让 Agent 使用工具，无需把第三方 API Key 交给它。**

[English](README.md) · [首次接入](docs/getting-started.md) · [Helm 安装](charts/cred-broker/README.md) · [架构](docs/design/architecture.md) · [安全问题报告](SECURITY.md)

cred-broker 与 Agentgateway 集成，在 MCP 网关层按请求注入个人凭据。Agent 只需持有 Gateway Key。工具调用获准后，网关将用户的第三方 API Key 加入发往上游的请求。Agent 配置、提示词和工具参数里都无需填写这把密钥。

小林和小周共用一个 MCP 入口，各自持有不同的 Gateway Key。他们分别将自己的搜索服务密钥绑定给 `query`，调用时各用各的账号和额度。小林在网页上轮换密钥后，下一次授权检查就会使用新版本，无需修改 Agent 配置或重启网关。

## 调用时发生了什么

```mermaid
sequenceDiagram
    participant A as Agent
    participant G as Agentgateway
    participant B as cred-broker
    participant S as MCP 服务
    A->>G: tools/call 和 Gateway Key
    G->>G: 验证 Gateway Key
    G->>B: 通过 mTLS 发送可信 Key 标识、目标和工具名
    B->>B: 核对归属与绑定、读取凭据、提交审计
    B-->>G: 返回认证头设置指令或拒绝
    G->>G: 检查认证头与工具权限
    G->>S: 携带个人 Bearer 凭据转发获准请求
    S-->>G: 工具结果
    G-->>A: 工具结果
```

- **每个工具都能单独指定账号。** 可把一把密钥批量绑定给多个工具，也可为不同工具选择不同账号。专用单目标后端还可单独配置工具发现使用的凭据。
- **用户自行维护密钥。** 通过组织 OIDC 登录，添加、轮换、停用或删除个人密钥。管理页面和查询接口只返回元数据。
- **逐次审计凭据授权。** cred-broker 在提供密钥前记录授权决策。个人凭据模式下，绑定缺失、取密失败或审计写入失败均拒绝使用密钥。网关继续负责发钥、工具权限和转发。
- **默认只需部署一个服务。** SQLite 保存元数据，文件库用 AES-256-GCM 加密工具密钥，主密钥另行挂载。PostgreSQL 和 OpenBao 可独立选用。

![在自助页面按工具绑定凭据](docs/images/bindings.png)

## 一条命令安装

在仓库根目录运行以下命令，需要 Helm 3、kubectl 和 Linux amd64 集群。默认的 `standalone` 单用户模式可直接体验凭据管理，无需提前准备 OIDC、网关、证书、Secret、数据库、密钥服务或存储类。

**首个公开镜像可用前**，请先[准备集群可拉取的镜像](docs/getting-started.md)，在 Helm 命令中追加 `--set-string image="$IMAGE"`。使用 [0.1.0 预览版](docs/releases/v0.1.0.md)的 Chart 压缩包时，将 `./charts/cred-broker` 替换为 `./cred-broker-0.1.0.tgz`。

```sh
helm upgrade --install cred-broker ./charts/cred-broker -n broker --create-namespace --wait
kubectl -n broker exec deploy/cred-broker -c broker -- /cred-broker local-password
kubectl -n broker port-forward svc/cred-broker-management 8443:8443
```

保持端口转发运行，打开 [https://127.0.0.1:8443](https://127.0.0.1:8443)，使用第二条命令输出的随机口令登录。自签证书和口令会在服务重启时更新。为 `search` 添加测试密钥，在 `local` 下绑定 `query`，然后轮换。此时凭据版本应变为 2，绑定仍然保留。单用户模式不会向上游发送请求。

**需要保留数据？** 首次安装就加上 `--set persistence.enabled=true` 或 [values 文件](examples/persistent/values.yaml)，使用集群默认 StorageClass。默认的 `emptyDir` 会在 Pod 替换时丢失本地数据，后续启用 PVC 不会迁移旧数据。

## 接入真实网关

在独立实例选择 `mode=integrated`，按[首次接入指南](docs/getting-started.md)配置 OIDC、TLS、网关客户端 CA 和主密钥。登记网关及目标，再将每个可信 Key 标识登记给所属用户。参见 [Agentgateway 示例](examples/agentgateway/README.md)。已有实例先看[升级说明](charts/cred-broker/README.md#旧版升级)。

### 从源码验证端到端调用

在 Linux amd64 上准备 Go 1.27.5、Make、Bash、OpenSSL 和 Docker，在仓库根目录运行以下命令。

```sh
make standalone
```

测试自动启动 Agentgateway v1.7.0 和 Broker，使用模拟的身份提供方、MCP 服务和测试密钥，核对实际收到的认证头、同一会话中的密钥轮换和撤销。输出 `PASS` 后自动退出并清理。无需集群或真实工具账号。

## 适用范围

- 已接入 Agentgateway，支持 Streamable HTTP、Bearer 凭据、`tools/call` 以及可选的 `tools/list`。上游需允许无个人密钥初始化，并对每次请求单独验证身份。
- Broker、网关和上游能接触明文凭据。请仅接入不会回显凭据的可信上游，清理冲突认证头并在转发前校验注入结果。共用一把 Gateway Key 的客户端共用绑定。
- 任一本地存储后端都仅支持单副本。备份时同步保存元数据和密文，原主密钥分开保管。见[部署与恢复](docs/operations.md)和[故障测试](docs/faults.md)。

[用户指南](docs/self-service.md) · [管理接口](docs/api.md) · [验证结果](docs/validation.md) · [性能实测](docs/performance.md) · [变更记录](CHANGELOG.md) · [贡献指南](CONTRIBUTING.md) · [Apache-2.0](LICENSE) · [第三方声明](THIRD_PARTY_NOTICES.txt)
