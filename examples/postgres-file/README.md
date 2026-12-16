# OKD 上使用 PostgreSQL 和加密文件

适用于新安装。PostgreSQL 保存用户、绑定和审计记录，个人 API Key 加密后写入 PVC 的 `/data/secrets/`。无需 OpenBao。此组合要求 OIDC、单副本和持久卷。只有本地口令时，使用 [SQLite 和持久卷](../persistent/values.yaml)。

## 准备数据库和身份认证

1. 使用独立的数据库或空 schema，准备一个建表用的所有者和一个无所有权的登录角色 `cred_broker_runtime`。赋予运行角色数据库的 `CONNECT` 和 schema 的 `USAGE` 权限。两条连接串必须指向同一库和 schema。远端数据库证书须匹配连接串中的主机名。
2. 准备 [OIDC 机密客户端、服务端证书和网关客户端 CA](../../docs/getting-started.md#oidc)。在身份提供方登记管理域名的 HTTPS 回调地址。服务证书需覆盖管理域名和网关校验的服务名。Chart 只创建集群内 Service。
3. 在仓库外新建仅自己可读的目录，用 `PRIVATE` 指向该目录。将运行配置保存为 `broker.env`。替换示例值，连接串中的用户名和密码须按 URL 编码。

```dotenv
DATABASE_URL=postgresql://cred_broker_runtime:<password>@db.example.org:5432/cred_broker?sslmode=verify-full
OIDC_ISSUER=https://id.example.org
OIDC_CLIENT_ID=cred-broker
OIDC_CLIENT_SECRET=<client-secret>
OIDC_REDIRECT_URL=https://broker.example.org/callback
```

首次建表时另建 `owner.env`，只写一行所有者的 `DATABASE_URL`。若数据库使用私有 CA，在两条连接串末尾追加 `&sslrootcert=/outbound/ca.crt`，并在安装前创建 `cred-broker-outbound-ca` ConfigMap，其中 `ca.crt` 为可信根证书包。OIDC 也使用私有 CA 时，将对应根证书加入同一包，并在 `broker.env` 加入 `SSL_CERT_FILE=/outbound/ca.crt`。

## 首次安装

确认 `oc` 和 Helm 指向目标 OKD 集群。若独立项目尚不存在，先执行 `oc create namespace cred-broker`。准备好上面的文件后，用 Bash 执行以下命令。主密钥只在全新安装时生成一次，另行安全备份。

```bash
set -euo pipefail
oc -n cred-broker create secret generic cred-broker-env --from-env-file="$PRIVATE/broker.env"
oc -n cred-broker create secret tls cred-broker-tls --cert="$PRIVATE/tls.crt" --key="$PRIVATE/tls.key"
oc -n cred-broker create configmap cred-broker-gateway-ca --from-file=ca.crt="$PRIVATE/gateway-ca.crt"
openssl rand 32 | oc -n cred-broker create secret generic cred-broker-master --from-file=master=/dev/stdin
```

下载 [values.yaml](values.yaml)。默认申请 1Gi RWO 卷，使用集群默认 StorageClass，卷组由 OKD 分配。没有默认存储类时设置 `persistence.storageClass`。

```sh
CHART=https://github.com/chizhang21/cred-broker/releases/download/v0.1.1/cred-broker-0.1.1.tgz
```

**仅首次初始化空 schema** 时使用所有者 Secret 和安装前 Job。安装成功后删除这个临时 Secret。若安装中断，先检查建表是否已经完成。

```sh
oc -n cred-broker create secret generic cred-broker-owner --from-env-file="$PRIVATE/owner.env"
helm install cred-broker "$CHART" -n cred-broker -f values.yaml --wait \
  --set bootstrap.enabled=true,bootstrap.existingSecret=cred-broker-owner
oc -n cred-broker delete secret cred-broker-owner
```

**已初始化的同一文件后端** 使用下面的命令，保留原 PVC 和主密钥。重装时在 `values.yaml` 指定 `persistence.existingClaim`。不能用这份配置直接切换已有 OpenBao 实例。

```sh
helm upgrade --install cred-broker "$CHART" -n cred-broker -f values.yaml --wait
```

## 验收

```sh
oc -n cred-broker get deployment,svc,pvc
oc -n cred-broker rollout status deployment/cred-broker
```

确认一个就绪副本、两个 ClusterIP Service 和一个 Bound PVC。为管理域名单独配置受限的 TLS passthrough Route，指向 `cred-broker-management` 的 `https` 端口（8443）。验证 `/readyz` 返回 204，浏览器可完成 OIDC 登录。网关通过 mTLS 连接 `cred-broker:9443`。

由数据库所有者[登记网关和目标](../../docs/administration.md#可选的-postgresql)，再由[发钥管理员登记 Key 归属](../agentgateway/README.md#oidc-registration)。备份时保持 PostgreSQL 与 PVC 数据一致，单独保存主密钥。恢复时三者必须匹配。
