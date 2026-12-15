# Firecrawl 完整工具目录接入方案

2026-12-13，Agentgateway v1.7.0。**Firecrawl 采用独立的 MCP 入口和单目标 backend，分别授权发现与调用。** 已完成独立验证。存量网关、路由和静态凭据保持原状。发现与调用绑定已在 Broker 中实现，默认关闭个人发现。

## 为什么单独接入

[官方 API Key 接入](https://docs.firecrawl.dev/mcp-server)使用 `https://mcp.firecrawl.dev/v2/mcp` 和 HTTP Bearer。只给工具调用注入密钥时，能按名称查询额度，但依赖发现的客户端看不到该工具以及另外 39 个工具。

给聚合入口的 `tools/list` 统一注入个人密钥会把它转发给其他服务。v1.7.0 [根据分页游标选择目标](https://github.com/agentgateway/agentgateway/blob/v1.7.0/crates/agentgateway/src/mcp/handler.rs#L1549-L1616)，在[分发前统一执行一次检查](https://github.com/agentgateway/agentgateway/blob/v1.7.0/crates/agentgateway/src/mcp/handler.rs#L1169-L1213)。断网测试中，一次检查写入的合成认证头同时到达了三个模拟上游。即使某页只选中了一个上游，也不能由此认定 backend 只含一个目标。

## 验证记录

| 位置与凭据 | 操作 | 结果 |
| --- | --- | --- |
| 官方服务，匿名 | 初始化后发现 | 成功，返回 `firecrawl_scrape`、`firecrawl_search`、`firecrawl_parse` 三个工具 |
| 官方服务，一把真实密钥 | 匿名初始化后，仅在一次 `firecrawl_credit_usage` 调用传入 Bearer，参数为 `{"view":"current"}` | 只读额度查询成功。之后同一连接依次匿名、带认证、匿名发现，结果为 3、43、3 |
| 官方服务，同一把密钥 | 带认证初始化并保留返回的 MCP 会话 ID | 带认证发现 43 个，移除 Bearer 后回到 3 个 |
| 本地独立网关 → 官方服务 | 仅为绑定的测试身份在发现时注入 Bearer | 去掉网关的 `firecrawl_` 前缀后，43 个工具名及各自的 `inputSchema` 与同期直连结果逐项相同。同一会话换成未绑定的 Gateway Key 被拒绝 |
| 本地独立网关 → 官方服务 | 对同一会话先用未绑定身份，再切回原身份请求当前额度 | 未绑定身份在 Broker 被拒。原身份调用一次 `firecrawl_credit_usage` 成功，响应含数值类型的余额字段。未打印或保存额度 |
| OKD 临时网关 → 模拟上游 | `/mcp` 保留三目标模拟聚合，`/mcp/firecrawl` 单独配置检查。只用测试凭据 | 真实 Broker 对同一会话的两个测试身份分别授权，5 次发现使用正确凭据，4 次拒绝未转发。只绑定发现时调用被拒，独立绑定调用后可用另一把密钥调用 |

官方目录是本次密钥和服务版本下的快照，未抓取或搜索。真实测试只用了一把 Firecrawl 密钥，尚未证明两个真实账号间的会话切换、所有工具的执行权限或业务结果。[官方目录验证](../../../integration/firecrawl_test.go)使用实际适配器和 Broker 核心，登记与取密用内存实现。真实凭据未写到集群测试资源、PostgreSQL 或 OpenBao。使用 PostgreSQL 和 OpenBao 的[完整链路测试](../../../integration/management_test.go)仅使用合成密钥。

## 请求流程

1. 客户端显式添加 `/mcp/firecrawl` 连接。单独的 HTTPRoute 精确匹配该路径，指向 `firecrawl-only`，目标名固定为 `firecrawl`。只允许平台管理地址、TLS、路由及策略。禁止静态认证、后续认证头改写和其他目标。使用 [`prefixMode: Always`](https://github.com/agentgateway/agentgateway/blob/v1.7.0/controller/api/v1alpha1/agentgateway/agentgateway_backend_types.go#L656-L675) 延续多目标的名称，例如 `firecrawl_firecrawl_credit_usage`。
2. 网关严格认证 Gateway Key，再清除所有客户端提供的 `Authorization`、`X-Firecrawl-API-Key`、`X-Api-Key` 和 `Cookie`，包括重复值。[上游解析逻辑](https://github.com/firecrawl/firecrawl-mcp-server/blob/main/src/service/auth.ts#L451-L476)优先读取两个 API Key 头。初始化和通知不带个人密钥。
3. 对每次 `tools/list`，依次验证 mTLS 网关身份、已登记的独立 backend、唯一目标和可信 `apiKey.keyId`。只为有明确发现绑定的用户取密。缺失、撤销、超时、无效或重复的认证头均拒绝。分页也要重新检查，不跨身份缓存目录。
4. 对每次 `tools/call`，继续按网关拆前缀后的原始工具名查找调用绑定，再由网关执行工具授权。能列出 43 个工具只代表可见性。用户可为不同操作绑定不同密钥，发现用的密钥不会成为调用的默认值。

## 登记和绑定

新库初始化和旧库升级见[启动服务](../../administration.md)。先确认实际 backend 只有一个固定可信目标，再由平台执行类似的登记。

```sql
INSERT INTO targets (id, gateway_id, backend, service, mode, discovery_enabled)
VALUES ('fc', 'demo-gateway', 'firecrawl-only', 'firecrawl', 'Personal', true);
```

- 网关的 `metadata.backend` 必须等于 `firecrawl-only`，`service_names` 只能是 `["firecrawl"]`。路径、目标地址和策略由平台维护。
- 用户通过[独立绑定接口](../../api.md#发现绑定)分别指定发现和工具凭据。数据库用[独立绑定表和视图](../../../internal/broker/discovery.sql)检查所有者、目标和后端范围。即使只选中一个上游，同一网关的后端登记了多个目标也会拒绝发现。
- 需要停止个人发现时，将该目标的 `discovery_enabled` 设为 `false` 并保留检查策略。此举使新发现请求失败，调用绑定仍然独立生效。已有绑定在重新启用前需要复核。

## 复现与迁移条件

- `make poc` 在断网容器执行[聚合对照](../../../integration/fanout_test.go)。`make okd CONTEXT='<明确的 oc context>'` 用[临时资源](../../../integration/testdata/okd.yaml)验证单目标路由、发现授权与调用隔离。
- 复现官方目录验证时，在仓库根目录将已获授权的 Secret 的 **base64 字段** 直接传给[验证脚本](../../../hack/firecrawl.sh)。仅在受信任的本机 Docker 环境运行。脚本使用[专用配置](../../../integration/testdata/firecrawl.yaml)，不发布端口。默认只发初始化、初始化通知与发现请求。遇到分页时测试报错，需实现逐页比对后再判断目录是否完整。

```bash
set -o pipefail
oc get secret '<secret>' --context='<context>' -n '<namespace>' \
  -o 'jsonpath={.data.Authorization}' | bash hack/firecrawl.sh
```

已获只读额度查询授权时，可将命令末尾改为 `bash hack/firecrawl.sh --usage`。脚本先核对目录，在同一会话测试未绑定身份的拒绝，再切回已绑定身份，仅调用 `firecrawl_credit_usage`，参数固定为 `{"view":"current"}`。不执行抓取或搜索。单账号验证覆盖授权与拒绝，无法证明两个真实账号的身份隔离。

正式接入前，需另行授权，使用两个真实账号在独立入口验收身份切换、新旧会话和恢复会话。若客户端还能访问旧入口的共享身份，需要先解决重复工具和绕过个人授权的问题。迁移需另行确认，按[静态凭据迁移步骤](agentgateway.md#从静态凭据迁移)排空并隔离旧会话。失败时停用新入口，禁止自动回退到共享密钥。
