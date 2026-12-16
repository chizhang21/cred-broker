# From installation to the first call · 从安装到第一次调用

## Install

Use Helm 3 with Linux amd64 nodes. The default local login supports gateway calls. [Enable persistence](../charts/cred-broker/README.md#开启持久化) on first install to keep credentials across Pod replacements.

默认安装支持本地口令和网关调用。需要保留凭据时，首次安装就应开启持久化。已有 PostgreSQL、没有 OpenBao 时，请改用 [PostgreSQL 与加密文件示例](../examples/postgres-file/README.md)。

```sh
helm upgrade --install cred-broker https://github.com/chizhang21/cred-broker/releases/download/v0.1.1/cred-broker-0.1.1.tgz \
  -n cred-broker --create-namespace --wait
```

## Source image

For a development build on Kind, run these commands from the repository root instead. Set `CLUSTER` to the name of your Kind cluster.

仅在本地 Kind 测试源码时使用以下命令，`CLUSTER` 为集群名。

```sh
docker build --tag localhost/cred-broker:dev .
kind load docker-image localhost/cred-broker:dev --name "$CLUSTER"
helm upgrade --install cred-broker ./charts/cred-broker -n cred-broker --create-namespace --wait \
  --set-string image=localhost/cred-broker:dev
```

## Local login

Print the password and keep the port forward open. Open [https://127.0.0.1:8443](https://127.0.0.1:8443). The management certificate is self-signed. Use `local-cert` instead of `local-password` to export the public certificate. Passwords and sessions reset on process restart.

```sh
kubectl -n cred-broker exec deploy/cred-broker -c broker -- /cred-broker local-password
kubectl -n cred-broker port-forward svc/cred-broker-management 8443:8443
```

The first login shows no registered keys. [Pair Agentgateway and register its verified key ID](../examples/agentgateway/README.md). Refresh, add a personal credential for `search-api` and bind the original operation name `query`. Enter it manually if no catalog is configured. The agent uses only the gateway URL and Gateway Key.

使用上面的随机口令登录本机管理入口。登录口令和自签证书在进程重启时更新。首次登录没有 Key。管理员按 [Agentgateway 示例](../examples/agentgateway/README.md)配置双向 TLS 并登记 Key 标识后，刷新页面，为 `search-api` 保存个人 API Key，将原始工具名 `query` 绑定到这份凭据。没有目录时使用“手动添加”。请勿将本地管理入口对外公开。

## Local check · 本地验证

Run `make standalone` at the repository root on Linux amd64 with Go 1.27.5, OpenSSL, Bash, Make and Docker. The first run needs access to Go dependencies and the Agentgateway v1.7.0 image. The test uses a real gateway and synthetic credentials with a local MCP server. A passing run ends with `PASS` and removes its containers.

只想先确认调用链路时，运行 `make standalone`。测试会自动完成登录、登记、绑定、轮换和撤销，核对模拟上游收到的实际请求。需要验证浏览器操作时运行 `make ui-standalone`，依赖见[验证命令](testing.md)。两者均为自动退出的测试。

## OIDC

For multiple users, install with OIDC in a separate namespace and database. Gateway checks use the same mTLS protocol. Keep the original login method and data when upgrading an existing installation.

多人使用时，改用以下独立安装流程。两种登录方式共用同一套网关检查。已有本地实例和 OIDC 实例必须使用各自的数据库。

## 1. Prepare the platform · 准备平台资源

The example uses an existing namespace named `cred-broker-integrated`. Use a dedicated test gateway first. Prepare an OIDC confidential client with an HTTPS redirect ending in `/callback`, a TLS certificate for the management hostname and the service name the gateway verifies, and the CA of the gateway client certificate.

平台预先创建独立的命名空间 `cred-broker-integrated`。为管理端准备受限 HTTPS 入口，部署后转发到 `cred-broker-management:8443`，保留 Host 和同源请求。网关连接 `cred-broker:9443`，使用客户端证书。Chart 不会创建网关、OIDC 服务或公开入口。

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
  kubectl -n cred-broker-integrated create secret generic cred-broker-master --from-file=master="$PRIVATE/master"
  kubectl -n cred-broker-integrated create secret generic cred-broker-env --from-env-file="$PRIVATE/broker.env"
  kubectl -n cred-broker-integrated create secret tls cred-broker-tls --cert="$PRIVATE/tls.crt" --key="$PRIVATE/tls.key"
  kubectl -n cred-broker-integrated create configmap cred-broker-gateway-ca --from-file=ca.crt="$PRIVATE/gateway-ca.crt"
)
```

## 2. Install · 安装

Run from the source directory to use the example values files and the resources created above. The example enables a 1Gi PVC and uses the default StorageClass. Set `persistence.storageClass` if your cluster has no default.

```sh
helm upgrade --install cred-broker https://github.com/chizhang21/cred-broker/releases/download/v0.1.1/cred-broker-0.1.1.tgz \
  -n cred-broker-integrated --wait \
  --set mode=oidc \
  -f examples/minimal/values.yaml -f examples/persistent/values.yaml
kubectl -n cred-broker-integrated get deploy,svc,pvc
```

Expect one ready replica, two ClusterIP Services and a bound PVC. Check `/readyz` over HTTPS and sign in at the management hostname. For existing installations see the [upgrade instructions](../charts/cred-broker/README.md#旧版升级).

[最小示例](../examples/minimal/values.yaml)只提供工具名，不授予权限。此处叠加[持久化配置](../examples/persistent/values.yaml)。预期一个就绪副本、两个 ClusterIP 和一个已绑定 PVC。管理入口 `/readyz` 应返回 204。确认能登录后再登记用户。外部依赖可参考[已有库示例](../examples/postgres-openbao/values.yaml)。

## 3. Register and bind · 登记与绑定

Follow the [OIDC registration steps](../examples/agentgateway/README.md#oidc-registration) in the gateway example, using the namespace and certificates prepared above. Users and the registrar must sign in before they have a local user ID.

1. **平台管理员**核实发钥管理员的 OIDC 身份和登录后显示的用户 ID。按[登记示例](administration.md)配置 `demo-gateway`、`tools`、`search-server` 和 `search`。网关证书 URI SAN 必须与登记值一致。
2. **发钥方**给用户签发带有可信 `keyId` 的 Gateway Key。核实用户 ID 后，使用自己的管理会话调用[登记接口](api.md#操作)。成功返回 204。此接口只接收逻辑标识与用户 ID。
3. **用户**刷新页面，按[图示](self-service.md)为 `search` 添加个人 API 密钥，选择自己的网关 Key 和原始工具名 `query`，确认绑定。Agent 只配置 MCP 地址和 Gateway Key。
4. **平台管理员**按[网关说明](design/integrations/agentgateway.md)核对严格认证、可信元数据、mTLS、工具授权和转发前认证头校验。禁止在同一目标上保留会覆盖个人凭据的静态认证。

## 4. Verify · 验收

Use the MCP client to call the advertised tool with safe test inputs. Confirm which synthetic account served the request. Remove its binding and call again. The gateway should deny access before forwarding. Never record actual authorization headers.

在隔离的测试上游核对调用账号，解绑后再次调用应被拒绝，上游调用次数保持不变。网关返回的聚合工具名可能是 `search-server_query`，绑定时只使用 `query`。受限入口、恢复和故障排查见[运维指南](operations.md)。
