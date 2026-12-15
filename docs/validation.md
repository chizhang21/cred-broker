# 验证范围与限制

## 当前源码的本地回归

`make test`、`make helm` 和 `make integration` 已通过。隔离容器中的 Agentgateway v1.7.0 对接 Broker 和模拟 MCP 上游。本地口令分别验证了 SQLite 搭配加密文件和 OpenBao。未配证书时拒绝新握手，挂载后无需重启，网关缺少客户端证书仍被拒绝。实际调用覆盖登记前拒绝、绑定、同会话切换 Key、轮换、解绑和撤销。模拟 OIDC 覆盖全部四种存储组合。

在临时 Kind 集群（Kubernetes v1.37.0）用源码 Chart 和本地镜像默认安装，确认两个 ClusterIP Service、一个 Deployment、工具目录 ConfigMap 和无 PVC。使用 [Agentgateway 示例](../examples/agentgateway/README.md)在 Pod 启动后创建服务证书和客户端 CA。挂载前拒绝握手，挂载后 gRPC 客户端可完成 mTLS，未登记时授权仍被拒绝。Chrome 验证本地登录、管理员登记后刷新、添加个人凭据、手动添加工具、绑定、轮换和退出。直接调用 ExtMCP 确认使用新版本，撤销 Key 后拒绝。验收前后的 Pod UID 和容器 ID 一致。

另在独立命名空间用 v0.1.0 发布包和匹配摘要的镜像启用持久化，使用集群默认存储类。写入合成凭据并绑定到旧示例 Key 后升级到源码 Chart。核对原 PVC、主密钥 Secret、用户、凭据和历史绑定仍在，示例 Key 已停用。新目标 `search-api` 登记和绑定成功。更新工具目录再次替换 Pod，仍只提供新登记的目标。重新建立 mTLS 连接后，直接调用 ExtMCP 验证能从原卷解密并返回新目标绑定的合成密钥。

上述 Kind 验收直接调用 Broker 的 gRPC 接口。真实 Agentgateway 的转发和上游收包由隔离容器测试覆盖，本轮没有在集群安装 Agentgateway 控制器或验证示例策略的下发。

## v0.1.0 验证环境

以下结果来自 v0.1.0 的开发与回归测试。测试基于 Linux amd64、Agentgateway v1.7.0、PostgreSQL 17.6、OpenBao 2.5.0 和 Dex v2.43.1。除单列的 Firecrawl 实验外，均使用测试凭据与模拟 MCP 上游。复现步骤见[验证命令](testing.md)。

## v0.1.0 发布验收

v0.1.0 正式版沿用预览版的 Git 标签、镜像和全部发布附件。从 [GitHub 发布页](https://github.com/chizhang21/cred-broker/releases/tag/v0.1.0) 匿名下载 Chart、SBOM 和 SHA256SUMS，校验文件后逐一与 [Actions 产物](https://github.com/chizhang21/cred-broker/actions/runs/49293176535) 比对。GHCR 的 `0.1.0` 标签和 Chart 指定的摘要均可匿名拉取，镜像内程序与源码构建的版本逐字节一致。

在未预装 Broker 镜像的 Kind 集群（Kubernetes v1.37.0，Linux amd64）安装发布包，核对 Pod 的实际镜像摘要。使用 Chrome 登录、添加凭据、绑定 `query` 并轮换。确认原 Pod 升级后版本和绑定仍在，替换 Pod 后默认数据清空。另测启用持久化后重建、升级、保留卷和主密钥重装，以及从公开 Chart URL 直接安装。此项验证单用户模式，网关注入见下方集成测试。

## 安装和用户自助

| 场景 | 已验证的行为 |
| --- | --- |
| 单用户安装 | 默认 Helm 配置只提供 HTTPS 管理端。随机口令可登录，可保存、绑定、轮换、删除测试密钥。没有网关监听端口。Pod 替换后默认临时数据清空。 |
| 集成模式 | 浏览器登录后可按工具批量绑定、独立配置发现凭据并注销。两个 Dex 签发方的同名用户互相隔离。用户无法通过其他账号的旧页面提交修改。 |
| 真实网关 | [集成测试](../integration/management_test.go)核对网关转发的认证头，覆盖按工具选择、同一会话内轮换、禁用和撤销。对拒绝的请求同时核对 Broker 决定和上游收包。 |
| 存储组合 | SQLite 或 PostgreSQL 搭配文件库或 OpenBao，四种组合通过。替换为错误主密钥或无效令牌后就绪失败，受保护请求被拒。恢复原文件后同一会话可继续使用。 |
| 故障和恢复 | [存储故障](faults.md)覆盖磁盘写满、只读、权限不足和进程中断。PostgreSQL 与单节点 OpenBao 在隔离容器中验证了成对冷备、恢复和清理队列。 |

单元测试、集成测试和集群演练覆盖不同层次。参见[身份与授权检查](security-review.md)、[性能测量](performance.md)和[运维手册](operations.md)。

## OKD 持久化验收

在 OKD 4.22 的独立命名空间使用 `restricted-v2`、默认存储类提供的 NFS 4.1 卷和单副本 Broker。通过测试渲染器以 UBI 运行源码编译的二进制，沿用 Chart 的数据卷、Secret、服务端口和探针。集成模式使用隔离的 Dex。此项未验证公开镜像拉取。

- 在单用户模式仅设置 `persistence.enabled=true`。确认获得 1 GiB PVC 和独立的不可变主密钥 Secret，Pod 替换后凭据版本与绑定保留，卸载并指定原卷与密钥重装成功。
- 在集成模式对 Pod 重建、目录升级和保留卷重装分别验证 HTTPS 登录与 mTLS 取密。缺失客户端证书时请求被拒。
- 停写后把元数据和密文复制至新卷，检查 SQLite 完整性与外键，清除旧会话。缺少主密钥或密钥不匹配时无法打开文件库，恢复原主密钥后能读取原绑定并完成取密。

本次验证未覆盖跨 UID 恢复、网络分区、多副本写入或其他存储实现。使用自己的存储类复测时，请遵循[冷备与恢复步骤](operations.md#默认存储的上线与恢复)。

## Firecrawl 独立验证

[独立验证](design/integrations/firecrawl.md)中，匿名发现 3 个工具，使用一个授权账号后发现 43 个，工具名和输入结构与同期直连结果一致。未绑定身份被拒，切回原身份后只读额度查询成功。未执行抓取或搜索。工具目录可能变化，双用户隔离使用模拟上游验证。

[聚合发现测试](../integration/fanout_test.go)显示，一次发现注入可能到达同批多个目标。因此个人发现必须使用专用单目标后端，并与工具调用授权分开配置。

## 迁移结论

本地 v1.7.0 文件配置对照中，目标同时配置静态认证和个人注入时，后续静态认证覆盖了已通过 Guardrails 校验的个人头。移除静态策略并热更新后，新会话使用了个人密钥，旧会话仍使用静态值。重启后，旧会话的恢复请求被阻止，新会话使用个人密钥。

[TestOKDCutover](../integration/cutover_test.go) 在临时 OKD 单目标入口使用两个测试身份、实际适配器和 Broker 核心、PostgreSQL 与 OpenBao。模拟上游逐次比对 `tools/list` 和 `tools/call` 的认证头。保留相同的 Broker、用户绑定和上游进程，只更新临时网关。

| 阶段 | 上游观测 |
| --- | --- |
| 同时配置合成静态凭据和个人注入 | 旧会话的发现与调用均携带静态值 |
| 移除静态策略，网关 Pod UID 不变 | 新会话在 Alice 和 Bob 间切换时使用各自的个人值。旧会话仍使用静态值 |
| 等待旧 Pod 删除，核对新 UID | 两人的新会话均使用各自的个人值。Bob 复用最初的旧会话 ID、Alice 复用热更新后建立的会话 ID，发现与调用均返回 HTTP 200，使用各自的个人值 |

**禁止仅靠热更新切换存量会话。** 本地和 OKD 对旧会话 ID 的处理不同。验收时必须确认每种会话要么明确拒绝且无上游请求，要么只使用当前身份获准的凭据。网络错误不计为拒绝。滚动更新完成时旧 Pod 可能仍在退出，脚本会额外等待删除。
