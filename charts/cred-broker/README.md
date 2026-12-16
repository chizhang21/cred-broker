# cred-broker Helm 安装

cred-broker 与 Agentgateway 集成，在网关转发时注入个人 API Key，Agent 只持有 Gateway Key。使用 Helm 3 安装。

**默认只适合临时试用。** SQLite 和加密文件共用 `emptyDir`。容器在同一个 Pod 内重启时数据仍在，Pod 删除或替换会丢失本地数据。要保留数据，请在首次安装时[开启持久化](#开启持久化)。已有 PVC 或外部后端请先看[旧版升级](#旧版升级)。

## 默认安装

发布包内的 Chart 使用摘要锁定 Linux amd64 镜像。使用内部镜像时，在 Helm 命令中追加 `--set-string image="$IMAGE"`，其中 `IMAGE` 是节点可拉取的地址。全部可配置项见源仓库 `examples/full/values.yaml`。

```sh
CHART=https://github.com/chizhang21/cred-broker/releases/download/v0.1.1/cred-broker-0.1.1.tgz
IMAGE=ghcr.io/chizhang21/cred-broker:0.1.1
helm upgrade --install cred-broker "$CHART" -n cred-broker --create-namespace --wait
```

默认 `mode: local` 创建一个单副本 Deployment、工具目录 ConfigMap 和两个 ClusterIP Service。管理入口为 `cred-broker-management:8443`，网关检查入口为 `cred-broker:9443`。无需预建 Secret、StorageClass、OIDC 或网关。缺少网关证书或信任根时，管理端可以登录，网关握手会被拒绝。

```sh
kubectl -n cred-broker exec deploy/cred-broker -c broker -- /cred-broker local-password
kubectl -n cred-broker port-forward svc/cred-broker-management 8443:8443
```

打开 [https://127.0.0.1:8443](https://127.0.0.1:8443)，用第一条命令显示的随机口令登录。首次登录时没有可用 Key。按下方[接入网关](#接入网关)完成登记后刷新，再添加个人凭据并绑定工具。不要公开单用户入口。仅向可信管理员授予 Pod exec 权限。

每次进程启动生成新口令和自签 HTTPS 证书，旧会话失效。使用 `kubectl -n cred-broker exec deploy/cred-broker -c broker -- /cred-broker local-cert` 可导出当前公开证书以核对浏览器指纹或交给 curl 的 `--cacert`。口令和临时主密钥位于 Pod 内存卷，均不写入 Helm values。

## 开启持久化

要跨 Pod 保留数据，请在 `broker-values.yaml` 中写入以下配置，并用下面的命令代替默认安装命令。

```yaml
persistence:
  enabled: true
```

```sh
helm upgrade --install cred-broker "$CHART" -n cred-broker --create-namespace -f broker-values.yaml --wait
```

- 新建的 PVC 默认为 1Gi、ReadWriteOnce。省略 `persistence.storageClass` 或设为 `""` 时，模板省略 `storageClassName`，由集群分配默认 StorageClass。需要指定存储类或容量时设置 `persistence.storageClass` 和 `persistence.size`。
- 复用已有 PVC 时保留 `enabled: true` 并设置 `persistence.existingClaim`。Chart 只挂载该卷，忽略容量和存储类配置。重装时同时复用原主密钥。
- 从临时模式开启持久化会替换 Pod，**不会迁移 `emptyDir` 中的数据**。在使用真实凭据前启用持久化。

本地口令配合文件库启用持久化时，同一镜像的初始化容器首次生成 32 字节随机主密钥，写入独立的不可变 Secret `cred-broker-local-master`。Chart 创建专用 ServiceAccount、Role 和 RoleBinding，只允许读取和补丁更新这一个 Secret。短时 API 令牌仅投射给初始化容器。主容器从只读内存卷读密钥。每次启动 Pod 时，初始化容器需访问 Kubernetes API。若已有主密钥 Secret，指定 `existingSecrets.master` 即可省去初始化容器和对应的权限资源。

卸载保留 Chart 创建的 PVC 和主密钥 Secret，删除命名空间可能同时删除两者，请分开备份。重装时在原命名空间同时复用两项，按原 release 名称替换以下示例。

```yaml
persistence:
  enabled: true
  existingClaim: cred-broker-data
existingSecrets:
  master: cred-broker-local-master
```

## 接入网关

两种登录方式都要求网关使用双向 TLS。使用专用命名空间，限制服务端 Secret 和网关 CA ConfigMap 的写权限。服务端证书覆盖策略校验的服务名，网关客户端证书必须拥有唯一的 URI SAN。Agentgateway 的测试证书和示例策略见源仓库 `examples/agentgateway/`。

### 本地口令

在默认安装所在命名空间创建 TLS Secret `cred-broker-tls`（`tls.crt`、`tls.key`）和 ConfigMap `cred-broker-gateway-ca`（`ca.crt`）。Kubernetes 挂载文件后，新连接会自动加载。网关侧同时配置客户端证书和服务端 CA。管理员确认 Key 属于本地用户后，从仓库根目录执行以下命令。先核对 JSON 中的证书 URI、Key 标识、后端名和服务名。

```sh
kubectl -n cred-broker exec -i deployment/cred-broker -c broker -- /cred-broker provision < examples/agentgateway/provision-local.json
```

同一份登记可重复执行。发钥方撤销 Gateway Key 时，管理员还需执行 `/cred-broker revoke <gatewayId> <keyId>` 使对应的凭据授权失效。已撤销的标识不能复用。登录口令不授予登记权限。

### 多用户 OIDC

以下示例使用预先创建的独立命名空间 `cred-broker-integrated`。已有实例升级时请使用原命名空间。选择 `mode: oidc`，准备 OIDC 机密客户端、证书、网关和下列资源。文件后端需要独立的主密钥。不要复用单用户模式的数据库。

| values 参数 | 默认资源 | 内容 |
| --- | --- | --- |
| `existingSecrets.env` | Secret `cred-broker-env` | `OIDC_ISSUER`、`OIDC_CLIENT_ID`、`OIDC_CLIENT_SECRET`、`OIDC_REDIRECT_URL`，回调使用管理端 HTTPS 地址的 `/callback` 路径 |
| `existingSecrets.tls` | Secret `cred-broker-tls` | `tls.crt`、`tls.key`，覆盖管理入口和网关校验的服务名 |
| `existingSecrets.master` | Secret `cred-broker-master` | 仅文件后端。独立 Secret 的 `master` 键保存 32 个原始随机字节，只读挂载至 `/keys/master` |
| `existingConfigMaps.gatewayCA` | ConfigMap `cred-broker-gateway-ca` | `ca.crt`，验证网关客户端证书 |
| `existingConfigMaps.outboundCA` | ConfigMap `cred-broker-outbound-ca` | 可选的 `ca.crt`，挂载至 `/outbound/ca.crt`。私有 OIDC 或 OpenBao 需要时，在环境 Secret 中设置 `SSL_CERT_FILE=/outbound/ca.crt` |

首次创建文件后端的主密钥时，在 Bash 中执行一次。将其另行安全备份。重装或恢复时复用原密钥，重新生成将无法读取已有的密文。Helm 会保存 values，里面只放资源名和非敏感配置。

```bash
set -o pipefail
openssl rand 32 | kubectl -n cred-broker-integrated create secret generic cred-broker-master --from-file=master=/dev/stdin
```

```sh
helm upgrade --install cred-broker "$CHART" -n cred-broker-integrated --wait \
  --set mode=oidc,persistence.enabled=true
```

OIDC 安装在启动时要求证书和信任根已就绪。平台另行配置受限入口、OIDC 回调、网关认证和授权策略。详见源仓库的 `docs/getting-started.md` 与 `docs/design/integrations/agentgateway.md`。

### OIDC 首次登记

发钥管理员通过管理页面登录后复制用户 ID。平台核实身份后，用具备 Pod exec 权限的管理账号运行以下命令，按实际情况替换标识。SQLite 会在同一事务中登记网关、目标和发钥管理员，重复执行不得改变已有配置。每个目标单独运行一次。

```sh
kubectl -n cred-broker-integrated exec -i deployment/cred-broker -- /cred-broker provision <<'JSON'
{"gatewayId":"demo-gateway","clientURI":"spiffe://example.org/ns/gateways/sa/gateway","registrarUserId":"<发钥管理员用户 ID>","targetId":"search","backend":"tools","service":"search-server","mode":"Personal","discoveryEnabled":false}
JSON
```

`clientURI` 必须匹配网关客户端证书的唯一 URI SAN。只有专用单目标后端才可启用个人发现。PostgreSQL 部署由数据库所有者登记相同信息。网关负责签发 Gateway Key 并设置可信的逻辑 `keyId`。

发钥方核实用户 ID 和归属后，使用发钥管理员的 OIDC 会话向管理端提交 `PUT /v1/gateways/demo-gateway/keys/<keyId>`，带 `X-Cred-Broker: 1` 和 `Content-Type: application/json` 请求头，正文为 `{"ownerId":"<用户 ID>"}`。返回 204 后用户刷新页面，保存个人工具密钥并选择需要绑定的工具。请勿提交 Gateway Key 明文。

## 存储与配置

本地口令要求 SQLite，密钥可以使用加密文件或 OpenBao。OIDC 支持下表所有组合。使用 SQLite 和 OpenBao 的示例见 `examples/openbao/values.yaml`。

| `metadata.backend` | `secrets.backend` | 本地 `/data` 内容 | 额外依赖 |
| --- | --- | --- | --- |
| `sqlite` | `file` | SQLite、加密文件 | 本地口令自动生成主密钥，OIDC 需提供 |
| `sqlite` | `openbao` | SQLite | OpenBao |
| `postgres` | `file` | 加密文件 | PostgreSQL、主密钥 |
| `postgres` | `openbao` | 无需 PVC | PostgreSQL、OpenBao |

- 混合使用一个本地后端和一个外部后端时，必须设置 `persistence.enabled=true`。PostgreSQL 会固定文件库身份，丢失文件库后无法重新打开。SQLite 丢失则会遗失 OpenBao 密钥引用和清理队列。
- SQLite 初次启动在 `/data/metadata/broker.db` 初始化元数据。文件后端将密文保存至 `/data/secrets/`。两者任一启用时，部署采用 `Recreate`，最多一个副本。使用支持文件锁、目录锁、硬链接、原子重命名和目录同步的 Linux 持久卷，禁止多实例共用数据目录。重建 Pod 时保持数据目录的 UID 和访问权限。
- Chart 创建的 PVC 标注 `helm.sh/resource-policy: keep`，Helm 卸载时保留。删除命名空间仍可能删除数据，停机备份时同时保留元数据和密文，主密钥单独保管。PostgreSQL 与 OpenBao 同时启用时不挂载本地数据卷。
- 常规 Kubernetes 默认设置 `fsGroup: 65532` 以便非 root 进程写卷。检测到 OpenShift API 时，由 SCC 分配卷组。可设置 `persistence.fsGroup` 为项目允许的组 ID。离线渲染 OKD 清单时在 `helm template` 中加 `--api-versions security.openshift.io/v1`。
- PostgreSQL 使用环境 Secret 的 `DATABASE_URL`，指定非所有者角色 `cred_broker_runtime`。远端连接使用 `sslmode=verify-full`，私有根可指定 `sslrootcert=/outbound/ca.crt`。
- OpenBao KV v2 使用环境 Secret 的 `BAO_KV_URL`，另准备 `existingSecrets.bao`（默认 `cred-broker-bao`）的 `token` 键。Chart 设置 `BAO_TOKEN_FILE=/bao/token`。移除环境 Secret 中的 `BAO_TOKEN` 和不适用的后端配置。
- 默认工具目录为空。可在 `broker-values.yaml` 增加 `toolCatalog`，按已登记的 `targetId` 列出原始工具名，如 `toolCatalog: {search: [query, fetch]}`。目录只供用户选择，更新会触发 Pod 重建。

## 首次初始化 PostgreSQL

只对空库启用 `bootstrap.enabled`。预先创建 `cred_broker_runtime` 登录角色，授予数据库连接和 schema 使用权限。另建独立 Secret `cred-broker-owner`，其 `DATABASE_URL` 指向同库同 schema 的所有者。使用内置加密文件存储时，参见源仓库 `examples/postgres-file/README.md` 中的 OKD 安装步骤。以下示例使用 PostgreSQL 和 OpenBao。

```sh
helm install cred-broker "$CHART" -n cred-broker-integrated --set-string image="$IMAGE" --wait \
  --set mode=oidc,metadata.backend=postgres,secrets.backend=openbao \
  --set bootstrap.enabled=true,bootstrap.existingSecret=cred-broker-owner
```

`pre-install` Job 使用同一镜像执行 `bootstrap-db`，建表并授权。安装后移除所有者 Secret。卸载或安装失败不会回滚已提交的外部数据库变更，重装前先核对库状态。已有数据库关闭此选项，升级时不会执行该 Job。

## 旧版升级

**保持原登录方式。** v0.1.0 的 `standalone` 和 `integrated` 分别兼容 `local` 和 `oidc`。更早没有设置模式的部署使用 `oidc`。在线升级会检查当前 Deployment，拒绝切换身份模式。离线渲染需要人工核对。SQLite 持久记录身份模式，两个模式不可共用数据库。

**原单用户 PVC** 中的示例 Key `local` 升级后停用，保留原有目标、凭据和绑定，不会将其用于真实调用。原目标已占用 `search`，请用新的目标 ID（例如 `search-api`）登记、保存个人凭据和绑定。升级会替换 Pod，临时卷数据不会保留。

**已有 PVC 的实例**升级前备份，显式设置 `persistence.enabled=true`，保留原有卷名、存储类、容量和主密钥。此前手动指定过 `persistence.existingClaim` 的实例继续指定原值。在线升级时，Chart 会拒绝从已有 PVC 切回临时存储。

**已有 PostgreSQL 和 OpenBao 的实例**先备份，核对原有数据库版本并在需要时先完成迁移。保留现有 Secret、ConfigMap 和工具目录设置，使用原 values 文件，显式指定后端。将这两个选项写入后续使用的 values 文件，避免 `--reuse-values` 遗漏新版的默认字段。

```sh
helm upgrade cred-broker "$CHART" -n cred-broker-integrated -f broker-values.yaml --wait \
  --set-string image="$IMAGE" \
  --set mode=oidc,metadata.backend=postgres,secrets.backend=openbao
```

更换存储需要单独迁移与验证。在线升级时 Chart 拒绝自动切换存储后端或 PVC。

在源仓库运行 `make helm` 可离线检查四种组合、安装和升级模板，不会访问集群。
