# From installation to the first call · 从安装到第一次调用

## Single-user install · 单用户安装

Use a Linux amd64 image your cluster can pull. Before the public release, build a copy in a registry you control. The example below uses a placeholder registry. Change it before running the commands. Skip building and pushing if the image is already available.

首次公开发布前可使用组织的内部仓库，按实际地址替换示例。已有镜像时只需设置 `IMAGE` 并从 Helm 安装步骤开始。集群节点需要能拉取该镜像。

```sh
IMAGE=registry.example.org/team/cred-broker:0.1.0
docker build --platform linux/amd64 -t "$IMAGE" .
docker push "$IMAGE"
```

For an isolated first run, use an empty namespace. The only application image is cred-broker. The first command deploys the service, the second prints a random local password, and the third opens a loopback tunnel.

```sh
helm upgrade --install cred-broker ./charts/cred-broker -n broker-local --create-namespace --wait --set-string image="$IMAGE"
kubectl -n broker-local exec deploy/cred-broker -c broker -- /cred-broker local-password
kubectl -n broker-local port-forward svc/cred-broker-management 8443:8443
```

Open [https://127.0.0.1:8443](https://127.0.0.1:8443) with the self-signed certificate. Use a test credential for `search` and bind it to `query`. The local key ID is an example. There is no live upstream or gateway listener. Passwords and sessions reset on process restart. Use `local-cert` in place of `local-password` to export the public certificate.

默认 `mode=standalone` 无需预建应用资源。登录后试用保存、绑定、轮换和删除。首条命令默认使用 `emptyDir`，替换 Pod 时删除本地数据。要保留数据，首次安装就加 `-f examples/persistent/values.yaml`。这一项会启用 PVC 和独立的 Kubernetes 主密钥 Secret。省略存储类时使用集群默认 StorageClass。既有数据不会从临时目录自动迁移。

For persistence, add `-f examples/persistent/values.yaml` on first install. The default `emptyDir` loses data when the Pod is replaced. See [storage and reinstallation](../charts/cred-broker/README.md#开启持久化).

## Local check · 本地验证

Run `make standalone` at the repository root on Linux amd64 with Go 1.27.5, OpenSSL, Bash, Make and Docker. The first run needs access to Go dependencies and the Agentgateway v1.7.0 image. The test uses a real gateway and synthetic credentials with a local MCP server. A passing run ends with `PASS` and removes its containers.

只想先确认调用链路时，运行 `make standalone`。测试会自动完成登录、登记、绑定、轮换和撤销，核对模拟上游收到的实际请求。需要验证浏览器操作时运行 `make ui-standalone`，依赖见[验证命令](testing.md)。两者均为自动退出的测试。

The following steps use a separate `mode=integrated` release for real gateway traffic. Skip them for a local management trial.

以下步骤面向真实网关接入。请使用独立的命名空间和存储。不要在单用户实例上原地切换身份模式。

## 1. Prepare the platform · 准备平台资源

The example uses an existing namespace named `broker`. Use a dedicated test gateway first. Prepare an OIDC confidential client with an HTTPS redirect ending in `/callback`, a TLS certificate for the management hostname and the service name the gateway verifies, and the CA of the gateway client certificate.

平台准备独立的命名空间。为管理端准备受限 HTTPS 入口，部署后转发到 `cred-broker-management:8443`，保留 Host 和同源请求。网关连接 `cred-broker:9443`，使用客户端证书。Chart 不会创建网关、OIDC 服务或公开入口。

Create a protected file outside the checkout with the four keys below, substituting actual values. Keep credentials out of Helm values, shell history and source control.

在仓库外创建仅管理员可读的 `broker.env`，填写真实值。使用自签根证书时参见 [CA 挂载说明](../charts/cred-broker/README.md#接入网关)。

```dotenv
OIDC_ISSUER=https://id.example.org
OIDC_CLIENT_ID=cred-broker
OIDC_CLIENT_SECRET=<client secret>
OIDC_REDIRECT_URL=https://broker.example.org/callback
```

Set `PRIVATE` to the protected directory holding the files. Generate the master key **only for a new, empty deployment**. Securely back up the original key separately. For recovery, use the matching data and original key.

仅第一次安装时生成主密钥。先确认目标命名空间和文件路径正确，避免覆盖原密钥。以下代码使用 Bash，`PRIVATE` 指向包含上述文件及证书的受保护目录。

```bash
(
  set -euo pipefail
  umask 077
  : "${PRIVATE:?set PRIVATE to the protected directory}"
  test ! -e "$PRIVATE/master"
  openssl rand 32 > "$PRIVATE/master"
  kubectl -n broker create secret generic cred-broker-master --from-file=master="$PRIVATE/master"
  kubectl -n broker create secret generic cred-broker-env --from-env-file="$PRIVATE/broker.env"
  kubectl -n broker create secret tls cred-broker-tls --cert="$PRIVATE/tls.crt" --key="$PRIVATE/tls.key"
  kubectl -n broker create configmap cred-broker-gateway-ca --from-file=ca.crt="$PRIVATE/gateway-ca.crt"
)
```

## 2. Install · 安装

For a real gateway use the pre-created resources above. The example enables a 1Gi PVC and uses the default StorageClass. Set `persistence.storageClass` if your cluster has no default.

```sh
helm upgrade --install cred-broker ./charts/cred-broker -n broker --wait \
  --set-string image="$IMAGE" --set mode=integrated \
  -f examples/minimal/values.yaml -f examples/persistent/values.yaml
kubectl -n broker get deploy,svc,pvc
```

Expect one ready replica, two ClusterIP Services and a bound PVC. Check `/readyz` over HTTPS and sign in at the management hostname. For existing installations see the [upgrade instructions](../charts/cred-broker/README.md#旧版升级).

[最小示例](../examples/minimal/values.yaml)只提供工具名，不授予权限。此处叠加[持久化配置](../examples/persistent/values.yaml)。预期一个就绪副本、两个 ClusterIP 和一个已绑定 PVC。管理入口 `/readyz` 应返回 204。确认能登录后再登记用户。外部依赖可参考[已有库示例](../examples/postgres-openbao/values.yaml)。

## 3. Register and bind · 登记与绑定

Follow the [gateway example](../examples/agentgateway/README.md) for identifier mapping, the registration request and a test policy. Users and the registrar must sign in before they have a local user ID.

1. **平台管理员**核实发钥管理员的 OIDC 身份和登录后显示的用户 ID。按[登记示例](administration.md)配置 `okd-main`、`tools`、`search-server` 和 `search`。网关证书 URI SAN 必须与登记值一致。
2. **发钥方**给用户签发带有可信 `keyId` 的 Gateway Key。核实用户 ID 后，使用自己的管理会话调用[登记接口](api.md#操作)。成功返回 204。此接口只接收逻辑标识与用户 ID。
3. **用户**刷新页面，按[图示](self-service.md)为 `search` 添加个人 API 密钥，选择自己的网关 Key 和原始工具名 `query`，确认绑定。Agent 只配置 MCP 地址和 Gateway Key。
4. **平台管理员**按[网关说明](design/integrations/agentgateway.md)核对严格认证、可信元数据、mTLS、工具授权和转发前认证头校验。禁止在同一目标上保留会覆盖个人凭据的静态认证。

## 4. Verify · 验收

Use the MCP client to call the advertised tool with safe test inputs. Confirm which synthetic account served the request. Remove its binding and call again. The gateway should deny access before forwarding. Never record actual authorization headers.

在隔离的测试上游核对调用账号，解绑后再次调用应被拒绝，上游调用次数保持不变。网关返回的聚合工具名可能是 `search-server_query`，绑定时只使用 `query`。受限入口、恢复和故障排查见[运维指南](operations.md)。
