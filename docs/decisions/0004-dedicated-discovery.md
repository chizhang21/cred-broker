---
status: accepted
date: 2026-12-12
---

# 单目标后端独立授权工具发现

## 背景

Firecrawl 允许匿名初始化，但匿名发现只能看到部分工具。Agentgateway v1.7.0 在聚合发现时把同一次认证头修改发到多个上游。实测见[验证记录](../validation.md#firecrawl-独立验证)。

## 决策

扩展 [ADR-0001](0001-gateway-independent-credential-broker.md) 的用途范围。网关继续负责发现、会话、工具授权与转发，Broker 可单独授权一次发现请求使用个人凭据。

- 平台仅为已核对的专用单目标 `Personal` 后端启用个人发现。默认关闭。每页都检查实际选中的目标和登记的后端范围。
- 沿用 [ADR-0002](0002-identity-and-authorization.md) 的可信网关身份与 Key 归属。发现绑定按 `(gatewayId, keyId, targetId)` 唯一选择，工具调用继续按原始工具名分别选择。两种绑定可以指向同一份个人凭据，彼此没有隐式授权。
- 沿用 [ADR-0003](0003-credential-storage.md) 的版本和删除语义。发现使用独立关系表，避免与真实工具名冲突。审计按用途区分。

## 影响

客户端需要连接独立入口。平台负责保证实际拓扑和登记一致，禁止后续策略覆盖认证头。停用个人发现会阻止新的发现授权，已有调用授权仍生效。旧的共享入口需要单独安排迁移，见 [Firecrawl 接入](../design/integrations/firecrawl.md)。
