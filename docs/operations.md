# 部署与恢复

默认使用 [Helm](../charts/cred-broker/README.md) 部署 SQLite 和加密文件。默认安装自动生成本地口令、管理端自签证书和文件库主密钥。平台配置网关和双向 TLS，也可以启用 OIDC。默认 `emptyDir` 随 Pod 删除，仅适合临时验证。实验脚本中的开发令牌、本地信任认证、内存用户和单份解封材料只在测试中使用。

## 安装选择

- `local` 是 Helm 默认的本地口令登录。按[安装说明](../charts/cred-broker/README.md#默认安装)使用端口转发，不要公开管理入口。服务启动会清空旧本地会话，口令和自签管理证书仅在本次进程有效。
- `oidc` 提供多人登录。直接运行二进制且未设置 `CRED_BROKER_MODE` 时，仍要求 OIDC。原 `standalone` 和 `integrated` 分别对应 `local` 和 `oidc`，两种身份模式不能共用 SQLite 数据库。
- 两者都监听 HTTPS 8443 和网关 mTLS 9443。本地口令模式允许先安装再挂载网关证书与信任根。缺少或无法解析这些文件时，新握手会失败。证书变更只影响挂载更新后的新连接，既有 gRPC 连接仍使用原先的身份。OIDC 模式在启动时加载证书。紧急撤销时先撤销网关访问权和 Broker 关联，再排空连接并按需重启。就绪检查只覆盖元数据库和密钥后端。
- [OpenBao](../examples/openbao/README.md) 可与 SQLite 配合使用。持久化 SQLite，单独挂载 OpenBao 的令牌。网关策略和凭据绑定流程保持不变。

[Helm 安装](../charts/cred-broker/README.md)和[原始清单](../deploy/broker.yaml)使用同一 Broker 镜像。选择一种方式管理同一实例。原始清单使用 PostgreSQL 和 OpenBao。选择 PostgreSQL 时，首次 Helm 安装可用独立所有者 Secret 执行 `bootstrap-db`，在一个事务内创建空库表和视图并应用运行角色权限，替代手动 `init-db` 和授权脚本。该命令不会创建数据库登录角色，也不会导入网关和目标。已有数据库关闭此选项。

管理端提供同源页面、API 和 OIDC 回调。受限入口需转发根路径、`/app.js`、`/app.css`、`/login`、`/callback`、`/logout` 及 `/v1/` 下的请求。保持 Host 与浏览器来源一致，禁用请求体和回调查询串日志。无需单独部署 Web 服务。镜像中的静态资源不依赖外部 CDN。

## 默认存储的上线与恢复

- 需要保留数据时，首次安装就设置 `persistence.enabled=true`。省略 `persistence.storageClass` 时使用集群默认 StorageClass。已有 PVC 的部署升级时显式保留此开关和原卷。更改工具目录或镜像也可能触发 Pod 替换，临时数据不会自动迁移到 PVC。
- 本地口令配合文件库持久化时自动创建独立的不可变主密钥 Secret。主容器没有挂载 Kubernetes API 令牌。若集群禁止初始化容器访问 API，可显式指定 `existingSecrets.master` 引用自备的 32 字节主密钥。重装或恢复需同时指定原有 `persistence.existingClaim` 与 `existingSecrets.master`。不要用空 Secret 替代原件。
- 本地后端仅支持 Linux 单副本。卷需支持 SQLite 文件锁、目录独占锁、硬链接、原子重命名和文件与目录同步。将 `/data` 交给 Broker 独占。默认私有目录和文件按 0700 和 0600 创建。验证容器能读主密钥并写入卷，重建时保持同一 UID。跨命名空间或更换 UID 时先停机，核对卷所有权、组、SCC 和 SELinux 标签，不能只看 PVC 的 Bound 状态。
- 主密钥文件放在独立只读挂载，内容为 32 个原始随机字节，不加换行。主密钥备份与数据备份分开保管。限制读取 Secret、exec 进入 Pod、修改工作负载和挂载卷的权限。不要直接替换主密钥。缺失或不匹配时恢复原件。每次取密都会重新验证密钥库。
- 首次启动自动创建 SQLite 结构。平台在发钥管理员登录后执行 [provision](administration.md)。配置可信网关与受限入口时遵守下方第 4、5 项。SQLite 没有独立的运行角色，拥有文件写权限即能修改登记和审计。需要数据库权限隔离时选择 PostgreSQL。
- 监控磁盘空间与 inode。SQLite 中的身份、凭据名称、绑定和审计是明文元数据。文件密钥库只加密个人 Tool Key。销毁会以认证空记录替换密文，保留每个历史引用的文件以便安全重试。备份和存储层旧数据块仍可能包含旧密文。

### 冷备和恢复

以下步骤只适用于已启用持久化的实例。**使用 `emptyDir` 时缩容到 0 会丢失本地数据。**

1. 隔离管理面和网关流量，等在途调用结束，将副本缩至 0，确认进程已停止。备份整个数据卷，包括 `metadata/` 和 `secrets/`。使用混合后端时，在相同停写窗口内同步备份对应的外部存储。加密保护并标记备份批次，另存原主密钥和部署配置。
2. 恢复到新的隔离卷，保留原始备份。启动前用受控维护环境中的 SQLite 客户端执行 `PRAGMA integrity_check;`、`PRAGMA foreign_key_check;` 和 `DELETE FROM sessions;`。确认完整性结果为 ok、无外键错误、旧会话已失效。核对快照之后的撤销、停用、轮换和删除，必要时先在上游撤销凭据。
3. 按原后端、同批次数据和原密钥启动单个实例。先用受控身份验证取密、拒绝、两类绑定和清理队列，再恢复流量。不能仅凭健康探针就放行。Helm 卸载保留自动创建的 PVC，重装时设置 `persistence.enabled=true` 和 `persistence.existingClaim`。
4. 若首次安装在建表或绑定文件库前中断，保留现场。仅在确定从未写入用户数据后，才可换新空卷重新安装。已有数据时恢复匹配的元数据和密文，禁止删除标识、重建主密钥或直接认领孤立的库。全新空卷无法与首次安装区分，重装时需核对原 PVC。

## 可选外部存储与通用配置

以下资源表对应[原始清单](../deploy/broker.yaml)。使用 Helm 时只准备选定的外部后端，默认存储跳过第 1 至 3 项。

1. 在专用的 PostgreSQL 库中指定可信 schema，限制其他角色建表。所有者按[启动说明](administration.md)执行建库或一次性升级，再登记网关、目标及登记方。旧库先做成对备份。
2. 平台创建独立的登录角色 `cred_broker_runtime`，仅授予连接该库、使用指定 schema 的权限，确保它不拥有表、不继承管理员权限。所有者在同一 schema 执行 [postgres-runtime.sql](../deploy/postgres-runtime.sql)。运行角色可添加审计事件，不能读改历史事件、修改平台登记、OIDC 身份或用户启停状态。脚本只追加授权，复用已有角色时还须核对并移除多余授权。
3. 在 OpenBao 的 `secret` 挂载点启用 KV v2，按[服务策略](../deploy/openbao.hcl)签发由外部续期或更换的短期令牌。新库保存 `BAO_KV_URL` 的地址摘要并拒绝直接换址。相同地址的实例替换无法检测。旧版 PostgreSQL 库只支持 OpenBao，未固定地址。请单独核实实例、挂载点、策略和数据。管理、清理和运行时共用进程，拥有合并权限。禁止把管理令牌或解封材料交给 Broker。
4. 登记 OIDC 机密客户端，使用 HTTPS 授权码回调和 S256 PKCE。签发方、授权地址、令牌地址及 JWKS 地址必须使用 HTTPS。Broker 访问发现文档、令牌端点和公钥时不跟随重定向。更换签发方后，旧会话不能在新签发方下使用。若要撤销旧身份持有的网关访问权，仍须撤销对应 Key 和关联。
5. 替换清单中的镜像，核对下面的同命名空间资源。限制 8443 到受信管理入口，9443 到网关。服务端最低 TLS 1.3，网关证书只能有一个 URI SAN。核对上游地址、后端作用域及服务名，按[网关接入](design/integrations/agentgateway.md)检查实际出站头。

| 资源 | 内容 |
| --- | --- |
| Secret `cred-broker-env` | `DATABASE_URL` 使用运行角色。另含 `BAO_KV_URL`、`OIDC_ISSUER`、`OIDC_CLIENT_ID`、`OIDC_CLIENT_SECRET`、`OIDC_REDIRECT_URL`。回调路径使用 `/callback` |
| Secret `cred-broker-bao` | 键 `token` 挂载到 `/bao/token`。清单已配置 `BAO_TOKEN_FILE`，环境中删除 `BAO_TOKEN` |
| TLS Secret `cred-broker-tls` | `tls.crt` 和 `tls.key`。证书覆盖管理入口和网关校验的服务名 |
| ConfigMap `cred-broker-gateway-ca` | `ca.crt` 仅用于验证网关客户端证书 |
| 可选 ConfigMap `cred-broker-outbound-ca` | 私有 CA 合集 `ca.crt`。OIDC 或 OpenBao 需要时，在环境 Secret 中设置 `SSL_CERT_FILE=/outbound/ca.crt`，文件需含所有所需信任根。远程 PostgreSQL 在连接串中指定 `sslmode=verify-full`，私有根可指定 `sslrootcert=/outbound/ca.crt` |

## 健康检查和轮换

- HTTPS 8443 的 `GET /livez` 返回 204，表示服务可响应。`GET /readyz` 使用两秒超时检查数据库连接和选定的密钥库，成功返回 204，依赖异常返回 503。文件库检查主密钥和库标识。OpenBao 探测使用不会生成的全零 UUID，期待 KV v2 的空错误列表和 404，不读取任何个人密钥。
- SQLite 数据库文件不可写或卷报告可用块耗尽时，就绪检查返回 503。探测不试写，也不持续检查 OIDC、网关或实际取密和销毁能力。审计写入失败时，受保护调用仍会被拒绝。另行监控可用容量、inode 和受控请求结果，见[故障演练](faults.md)。
- 更换服务令牌时先签发有效新令牌，更新 Secret 的 `token` 键并保留目录挂载。每次请求都读取文件，文件缺失或失效时拒绝使用旧值。等待每个副本收到新投影，核对就绪状态和受控业务请求，再撤销旧令牌。仅观察到 204 无法证明仍在有效期内的旧令牌已被替换。其他配置、证书和信任根更新后滚动重启。
- 监控就绪失败、`credential cleanup pending`、过期待清理对象和审计入库失败。审计写入失败时拒绝放行。通过受限审计角色按请求 ID 串联网关结果。代理、网关及追踪系统应排除认证头、Cookie、回调查询串和工具请求体。平台另行确定审计归档、访问和保留周期。

## PostgreSQL 与 OpenBao 成对冷备与隔离恢复

此流程对应 [make recovery](../hack/recovery.sh) 验证的同版本单节点环境。生产备份方式由存储管理方确定。

1. 停止入口流量和管理变更，等待在途请求结束，停止所有 Broker 副本及清理任务。确认两边都没有写入后干净停库。记录 PostgreSQL 与 OpenBao 版本、挂载点、策略、schema 和同一备份批次。加密保护备份，解封材料或 KMS 权限分开保管。备份也可能包含后来已经销毁的密钥。
2. 在隔离环境将同批次数据恢复到新目录，保留原副本。检查数据库、解封、TLS 与服务身份。恢复时先清空管理会话表 `sessions`，核对和撤销从快照恢复的旧令牌，按当前策略重新签发服务令牌。禁止混用不同批次的数据。
3. 按独立的变更记录补齐备份之后的停用、撤销、换钥、删除、登记及策略调整。无法确认的关联维持停用。在复核引用前不要放行流量或启动自动销毁。不得从历史版本代取当前不可读的密钥。
4. 在隔离环境验证受限角色、审计、两种绑定、拒绝路径和清理队列，确认当前版本仍有效，已删除版本确实完成销毁。再按[迁移验收](validation.md#迁移结论)核对新旧会话与实际收包。仅恢复到快照时点不能证明备份之后的撤销仍然生效。

## 常见现象与处理

| 现象 | 优先检查 |
| --- | --- |
| 单用户口令失效 | 服务重启后执行 `/cred-broker local-password` 重新获取。也可用 `local-cert` 核对公开证书 |
| 持久化初始化失败 | 检查初始化容器日志、Kubernetes API 连通性、专用 Role 和原主密钥 Secret。已有数据时禁止重新生成主密钥 |
| Pod 持续 Pending | PVC 的事件、默认 StorageClass 与 CSI 挂载事件。Bound 之后仍需确认实际读写、锁和同步能力 |
| 文件库无法打开 | 核对 `/keys/master` 是否为原 32 字节文件，Pod UID 和卷所有权是否匹配。检查是否已有另一实例持锁，保留旧卷和标识文件 |
| 页面一直等待登记 | 本地口令先检查管理员是否执行了 `provision`。OIDC 发钥管理员检查 issuer、用户 ID 和网关侧的逻辑 keyId。OIDC 登录不会自动认领 Gateway Key |
| 登录回调失败 | 核对公开 HTTPS 地址、`/callback`、Host、客户端 ID、签发方及 CA。禁止在访问日志中记录回调参数 |
| 工具出现在目录，调用却被拒绝 | 核对该 Gateway Key 对应的目标和原始工具名、调用绑定、凭据状态及工具 RBAC。发现绑定只控制目录 |
| 就绪成功但个人凭据调用全被拒绝 | 核对磁盘空间、inode、审计写权限、主密钥和 TLS。关联同一请求 ID 的 Broker 决定与网关转发结果，排查超时 |
| 升级提示存储变更 | 保留身份模式、原后端、主密钥与 PVC。保留原有的本地口令或 OIDC 登录方式，外部后端明确设置 `metadata.backend=postgres` 和 `secrets.backend=openbao`。不要绕过检查直接删除原卷 |
