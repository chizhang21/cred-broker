# 平台登记与服务配置

平台负责核对网关身份、目标和 Key 归属。两个登录方式都使用 HTTPS 8443 管理和 mTLS 9443 网关检查。首次接入参见[从安装到第一次调用](getting-started.md)。限制 Pod exec 权限，仅授权平台管理员。

## 本地登录

[默认安装](../charts/cred-broker/README.md#默认安装)使用 SQLite，无需外部身份服务。先按[接入步骤](../examples/agentgateway/README.md#1-configure-the-gateway)建立双向 TLS。核对网关证书的唯一 URI SAN 和网关已验证的逻辑 Key 标识后，管理员为本地用户登记。命令从标准输入读取 [JSON 文件](../examples/agentgateway/provision-local.json)，不包含 Gateway Key 或个人 API Key 明文。

```sh
kubectl -n cred-broker exec -i deployment/cred-broker -c broker -- /cred-broker provision < examples/agentgateway/provision-local.json
```

命令在同一事务中登记网关、目标和 Key 归属。成功时退出码为 0。重复登记不会覆盖路由或恢复已撤销的标识。仅持有登录口令的用户不能自行认领 Key。撤销时先在网关撤销实际密钥，再停用 Broker 关联。

```sh
kubectl -n cred-broker exec deployment/cred-broker -c broker -- /cred-broker revoke demo-gateway k_123
```

## OIDC 登录与 SQLite

直接运行二进制且未设置 `CRED_BROKER_MODE` 时沿用 OIDC。准备独占的可写 `DATA_DIR` 和另行挂载的 `MASTER_KEY_FILE`，配置下表的 OIDC 与 TLS 项，运行 `./cred-broker`。首次启动自动初始化 SQLite，无需执行建库命令。管理 API 监听 HTTPS 8443，ExtMCP 监听 mTLS 9443。Helm 安装已配置路径。

平台核实发钥管理员的登录身份和用户 ID 后，用下面的命令登记。将示例中的标识、网关客户端证书的唯一 URI SAN 和目标替换为实际值。可用同一配置重复执行，每个目标执行一次。直接运行二进制时可将第一行换成 `./cred-broker provision <<'JSON'`，沿用服务的存储环境变量。

```sh
kubectl -n cred-broker-integrated exec -i deployment/cred-broker -- /cred-broker provision <<'JSON'
{
  "gatewayId": "demo-gateway",
  "clientURI": "spiffe://example.org/ns/gateways/sa/gateway",
  "registrarUserId": "<已登录的发钥管理员 UUID>",
  "targetId": "search",
  "backend": "tools",
  "service": "search-server",
  "mode": "Personal",
  "discoveryEnabled": false
}
JSON
```

命令从标准输入读取一条 JSON，成功时退出码为 0。身份不匹配或配置冲突会回滚。该操作授予指定用户登记此网关 Key 归属的权限。限制 Pod 的 exec 权限，仅授权平台管理员。普通用户无法通过页面自行认领网关 Key。

接下来按[接口说明](api.md)登记 Gateway Key、录入并绑定个人密钥。配置网关时参照[接入说明](design/integrations/agentgateway.md)，逐目标验证实际出站请求。

## 可选的 PostgreSQL

1. 设置 `DATABASE_URL`。空库执行一次 `./cred-broker init-db`，包含[基础表](../internal/broker/schema.sql)和[发现绑定](../internal/broker/discovery.sql)。从仅支持调用的旧库升级时，备份后执行一次 `./cred-broker migrate-discovery`，再切换到新服务。两个命令按库的状态二选一。升级保留旧绑定，所有已有目标默认关闭个人发现。
2. 平台方登记网关客户端证书中的唯一 URI SAN、受信任的后端与目标，以及有发钥登记权限的 OIDC 身份。示例中的标识需要替换。

```sql
INSERT INTO gateways (id, client_uri)
VALUES ('demo-gateway', 'spiffe://example.org/ns/gateways/sa/gateway');
INSERT INTO targets (id, gateway_id, backend, service, mode)
VALUES ('search', 'demo-gateway', 'tools', 'search-server', 'Personal'),
       ('clock', 'demo-gateway', 'tools', 'clock-server', 'None');
INSERT INTO registrars (gateway_id, issuer, subject)
VALUES ('demo-gateway', 'https://id.example.org', 'registrar-sub');
```

3. 为独立的非所有者数据库角色 `cred_broker_runtime` 设置 schema 的 `USAGE`，由所有者执行[授权脚本](../deploy/postgres-runtime.sql)。把服务的 `DATABASE_URL` 换成运行角色连接串。配置外部 OIDC、选定的密钥库和 TLS。服务证书需覆盖两侧域名。运行 `./cred-broker`。管理 API 监听 HTTPS 8443，ExtMCP 监听 mTLS 9443。

## 运行环境

直接运行旧版配置时，服务按已有的 `DATABASE_URL` 和 `BAO_*` 选择对应的外部后端。显式选择本地后端时请移除冲突配置。配置错误或依赖故障时不会切换后端。

| 环境变量 | 用途 |
| --- | --- |
| `CRED_BROKER_MODE` | Helm 默认 `local`，直接启动未设置时要求 `oidc`。原 `standalone` 和 `integrated` 分别为两者的兼容名 |
| `METADATA_BACKEND`、`SECRETS_BACKEND` | 元数据可选 `sqlite` 或 `postgres`。个人凭据可选 `file` 或 `openbao` |
| `DATA_DIR` | 默认 `/data`。SQLite 使用 `metadata/broker.db`，文件库使用 `secrets/` |
| `MASTER_KEY_FILE` | 仅文件库需要，位于数据卷之外，含 32 个随机原始字节 |
| `DATABASE_URL` | PostgreSQL 连接串。远程连接使用 `sslmode=verify-full` 并配置信任链 |
| `TOOL_CATALOG_FILE` | 可选的 JSON 文件路径，按目标列出原始工具名，如 `{"search":["query","fetch"]}`。启动时加载，Helm 可直接配置 `toolCatalog` |
| `BAO_KV_URL` | KV v2 挂载根地址，例如 `https://bao.example.org:8200/v1/secret`。明文 HTTP 仅接受 `127.0.0.1` |
| `BAO_TOKEN_FILE` 或 `BAO_TOKEN` | 只配置一种。推荐挂载令牌文件，逐次读取。直接传环境变量时需重启换值。参见[权限示例](../deploy/openbao.hcl) |
| `OIDC_ISSUER`、`OIDC_CLIENT_ID`、`OIDC_CLIENT_SECRET` | 外部 OIDC 机密客户端 |
| `OIDC_REDIRECT_URL` | 已登记的 HTTPS 回调地址，路径为 `/callback` |
| `TLS_CERT`、`TLS_KEY`、`GATEWAY_CA` | PEM 服务证书、私钥、网关客户端 CA 文件路径。本地口令模式在网关握手时读取，OIDC 在启动时读取 |

[原始集群清单](../deploy/broker.yaml)使用 PostgreSQL 和 OpenBao，提供一个 Deployment 和两个 ClusterIP Service。替换镜像并按[部署与恢复](operations.md)准备 Secret 和 CA。清单固定使用 `cred-broker-bao` Secret 的 `token` 键，`cred-broker-env` 中不能再设置 `BAO_TOKEN`。HTTPS `/livez` 检查进程响应，`/readyz` 额外检查数据库和 OpenBao 元数据访问。

管理、运行时和清理任务共享一个进程。平台应限制对 9443 的访问，保护 OIDC 回调与管理端入口，禁止记录认证头和完整工具参数。服务不签发 Gateway Key，也不提供读取个人密钥的管理接口。
