---
status: accepted
date: 2026-12-12
---

# 采用独立服务 cred-broker 管理个人工具凭据

## Context and Problem Statement

OKD 上的 Agentgateway 通过一个 MCP backend 聚合多个工具服务。静态 `auth.secretRef` 为目标指定固定凭据。Alice 和 Bob 调用同一工具时各有自己的 Tool Key，Alice 还可能为同一服务保存多把 Key。

用户希望通过 API 自助管理凭据。Agent 只持有 Gateway Key。个人凭据的管理、选择和使用授权应由哪个组件负责？

## Decision Drivers

- 用户能录入、轮换、停用和绑定自己的 Tool Key。日常变更无需逐人修改网关配置或提交 GitOps 变更。
- Agent 无需取得 Tool Key 或额外的取密令牌。需要个人凭据的工具缺少绑定时拒绝调用。
- 复用已有网关和外部 OIDC 登录体系。接入其他网关时复用个人凭据和授权逻辑，各网关分别登记 Key 和绑定。

## Considered Options

1. 按用户配置网关目标和静态凭据
2. 为当前网关开发专用凭据扩展
3. 引入统一发现和代理工具连接的平台
4. 建设独立的凭据服务 cred-broker

## Decision Outcome

选择方案 4。用户自助管理、凭据归属、绑定和审计需要持续保存，生命周期跨越网关换钥和配置更新。将这些职责集中在 cred-broker，网关只需适配调用检查与凭据注入。

| 组件 | 负责的决定 |
| --- | --- |
| 外部 OIDC 身份提供方 | 登录管理端的用户是谁 |
| 网关 | 验证 Gateway Key，确认其逻辑标识并判断是否允许调用工具 |
| cred-broker | 这把 Gateway Key 能否在指定目标和操作上使用这份个人凭据 |
| 网关适配器 | 如何把可信调用上下文转成检查请求，并把决定转换为网关指令 |

首版以网关验证的 `keyId` 选择绑定，无需登记 Agent。同一把 Gateway Key 在同一目标和工具上使用同一份绑定。

初始实现接入 Agentgateway，处理 MCP `tools/call` 的 HTTP 认证头。[ADR-0004](0004-dedicated-discovery.md) 增加了可选的单目标发现授权。网关保留会话、工具访问控制和转发职责。cred-broker 不代理工具流量，不提供通用取密 API，也不维护第二套工具 RBAC。

### Consequences

- 新增个人凭据不增加网关目标。网关协议和密钥存储实现可分别替换。
- 受保护的调用增加一次同步检查。检查失败时拒绝调用，相关工具的可用性依赖凭据服务及其存储。
- 网关需接触明文 Tool Key。只接入能隔离单次请求、保护认证头并在注入失败时阻止转发的可信网关。

### Confirmation

采用范围为首版 MVP。实测结果、未覆盖的部署条件与迁移限制见[验证记录](../validation.md)。

- 两名用户并发调用同一工具，模拟上游分别收到正确的测试密钥。Agent 响应、日志和追踪中没有密钥。
- 录入、轮换或停用 Tool Key 后，网关目标和路由配置保持不变。
- 使用模拟网关适配器运行同一组允许和拒绝用例，核心授权逻辑无需修改。

## Pros and Cons of the Options

### 按用户配置网关目标和静态凭据

少量用户可直接复用现有配置。用户增长后，绑定变更会触发配置同步，难以提供自助管理。

### 为当前网关开发专用凭据扩展

可以直接使用网关上下文，首个集成更简单。用户绑定、管理 API 和审计仍需实现，若与网关协议耦合，接入第二个网关时会重复开发。

### 引入统一发现和代理工具连接的平台

可直接复用 [Warden](https://wardengateway.com/architecture/) 等平台的发现、代理和授权能力。现有网关已承担协议处理和转发，引入平台需重新划分流量和策略职责。

### 建设独立的凭据服务 cred-broker

不同网关共用凭据管理、使用授权和审计。团队需承担额外服务的运行成本，并验证每个适配器的安全边界。

## More Information

- [ADR-0002 · 身份关联与凭据使用授权](0002-identity-and-authorization.md)
- [ADR-0003 · 凭据存储与生命周期](0003-credential-storage.md)
- [架构拓扑和调用流程](../design/architecture.md)
- [Agentgateway 接入与迁移验证](../design/integrations/agentgateway.md)
