# 验证命令

使用 Go 1.27.5、Bash、OpenSSL、Docker。Chart 使用 Helm 3。浏览器测试使用 Chrome 或 Chromium、uv、Python 3.11、Playwright、curl 和 jq，需空闲的本机回环端口 8443、5556。恢复演练还需 `jq` 和 `tar`。OKD 测试使用 `oc` 和 `jq`，其中网关演练要求已安装 Agentgateway v1.7.0 控制器及 CRD。

| 命令 | 验证范围 |
| --- | --- |
| `make test` | 核心与适配器单元测试、竞态检测、Go vet。默认跳过外部依赖测试 |
| `make helm` | Helm lint、安装与升级渲染、Secret 隔离及工具名校验 |
| `make standalone` | 本地口令和模拟 OIDC、SQLite、文件库与真实 Agentgateway 的端到端测试，仅用回环网络，无 PostgreSQL 和 OpenBao |
| `make ui-standalone` | OIDC 登录的浏览器、Dex、SQLite 和加密文件，验证镜像内的初始化与自助流程 |
| `make ui` | 构建本地镜像，用临时数据库、OpenBao、Dex 和无头浏览器验证首次建库、登录及自助操作 |
| `make okd-local CONTEXT='<明确的 oc context>'` | 在独立 OKD 命名空间验证默认本地登录、未配证书拒绝握手、管理员登记、重复升级、Pod 替换、自动生成主密钥和已有卷重装。持久化部分需要默认存储类使用 Delete 回收策略 |
| `make okd-persistent CONTEXT='<明确的 oc context>'` | [OIDC 登录的本地存储验收](validation.md#okd-持久化验收)，使用两个临时 PVC 验证重建、升级、卸载保留和冷恢复。要求默认存储类使用 Delete 回收策略 |
| `make faults` | [写满、只读、删除失败和进程中断](faults.md) |
| `make performance` | [单机 10,000 条绑定及并发检查](performance.md)。另可用 `PERF_SECONDS=20 bash hack/performance.sh both` 对照 PostgreSQL |
| `make okd-helm CONTEXT='<明确的 oc context>'` | 临时命名空间中的 Helm 安装、升级、卸载和运行探测，详见[验收边界](validation.md#安装和用户自助) |
| `make poc` | 隔离容器中的真实网关、模拟 Broker 与 MCP，含聚合发现和静态凭据迁移对照 |
| `make integration` | 真实 Agentgateway、Broker 和模拟 MCP。本地口令覆盖 SQLite 搭配文件或 OpenBao，模拟 OIDC 覆盖全部四种存储组合 |
| `make oidc` | 两个隔离的 HTTPS Dex 实例，验证真实登录、会话、登记权限和签发方隔离 |
| `make recovery` | 持久化 PostgreSQL 与非开发模式 OpenBao 重启、成对冷备、新目录恢复和销毁队列 |
| `make okd CONTEXT='<明确的 oc context>'` | 在临时 OKD 命名空间验证聚合调用、单目标发现和双用户迁移，结束时按 UID 核对并清理 |
| `make okd-deployment CONTEXT='<明确的 oc context>'` | 在独立临时命名空间验证 Deployment、两个 Service、Dex、健康探针和 Secret 卷更新 |
| `make build` | 本地生成 `./cred-broker` |
| `docker build -t cred-broker:local .` | 构建非 root 服务镜像 |

OKD 脚本使用当前源码编译 Linux amd64 二进制并传入测试 Pod。需有创建和删除临时命名空间、创建测试资源及执行 Pod 命令的权限。迁移演练还会在该临时空间内修改测试 backend 的静态认证并滚动重启测试网关。测试专用数据库、开发模式 OpenBao 和测试密钥仅用于隔离环境。不要直接部署 `integration/testdata`。

Firecrawl 官方验收需单独运行[验证脚本](design/integrations/firecrawl.md#复现与迁移条件)。默认仅初始化及发现，传入 `--usage` 可额外验证只读额度调用。常规测试不访问官方服务。
