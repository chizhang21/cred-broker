---
status: accepted
date: 2026-12-12
---

# 以网关验证的 Key 标识选择个人凭据

## Context and Problem Statement

用户通过外部 OIDC 登录并管理自己的 Tool Key。Agent 运行时只持有 Gateway Key。cred-broker 如何确认一把 Gateway Key 可以使用哪些个人凭据，同时保留现有的发钥和换钥流程？

## Decision Drivers

- 首版无需注册 Agent。任何客户端使用同一把 Gateway Key，都会命中同一套绑定。
- 用户只能管理自己的凭据。Gateway Key 持有者不能读取、修改或任意指定密钥。
- 网关轮换密钥时尽量保留绑定。登记流程无需依赖特定网关的建钥回调。

## Considered Options

1. 将 Gateway Key 明文交给 cred-broker 再次验证
2. 为每个 Agent 注册身份并维护凭据绑定
3. 使用网关认证后的逻辑 Key 标识

## Decision Outcome

选择方案 3。**网关侧管理 Gateway Key 的签发、轮换和撤销。cred-broker 只认网关验证后的 Key 标识，首版不建 Agent 模型。**

`keyId` 是网关侧为一把逻辑 Key 分配的稳定、非秘密标识。它不能直接用于登录或调用工具。不同网关用 `gatewayId` 区分，`gatewayId` 由受信任的连接身份确定。

| 阶段 | 可信输入 | 处理 |
| --- | --- | --- |
| 用户登录 | 外部 OIDC 的 [`(iss, sub)`](https://openid.net/specs/openid-connect-core-1_0.html#ClaimStability) | 关联内部 `userId`。更换签发方需显式迁移，禁止按邮箱自动合并 |
| 登记 Gateway Key | 有登记权限的网关管理方确认 `gatewayId`、`keyId` 和所有者 | 建立 `(gatewayId, keyId) → userId`。不接收 Gateway Key 明文 |
| 用户绑定 | 管理会话中的 `userId` | 核对 Gateway Key 和 Tool Key 均归该用户所有，且凭据适用于指定目标 |
| 运行时选择 | 已认证网关、认证后的 `keyId`、受控目标和实际操作 | 按 `(gatewayId, keyId, targetId, operation)` 查找唯一生效的绑定，再核对归属和状态 |

[ADR-0004](0004-dedicated-discovery.md) 规定同一 Gateway Key 对每个专用目标可另设一份发现绑定。

一个用户可保管多把 Tool Key。每把 Gateway Key 对每个目标下的具体工具最多选用一把。同一 Gateway Key 由两个 Agent 共用时，两者不能通过自报身份切换密钥。确需不同绑定时可使用不同的 Gateway Key。

### 登记和撤销

网关发钥方通过[受限登记 API](../design/architecture.md)提交非秘密标识和归属。首版允许手动登记，发钥流程也可以直接调用同一 API。普通用户不能凭一个 `keyId` 认领 Gateway Key。已有密钥在完成登记前不能使用个人凭据。

- 轮换只改变密钥值时保留 `keyId` 和所有者。网关负责拒绝旧值。新建不同 `keyId` 时须单独登记和绑定。
- 撤销时网关使密钥失效，登记方停用对应关联。已撤销的标识不得分配给其他人。
- 禁用用户时，管理方需停用其关联并撤销网关访问权。仅退出 OIDC 会话不会撤销 Gateway Key。

### 授权边界

网关决定能否调用工具。cred-broker 独立检查网关范围、目标、绑定、凭据所有者和使用状态。携带个人凭据的调用需要双方都同意，检查顺序由网关决定。用户配置密钥不会扩大工具访问权。

### Consequences

- 复用现有网关权限和外部登录体系。无需维护 Agent 注册、用户组或第二套工具 RBAC。
- 网关管理方必须保证标识唯一、归属可信，并限制谁能修改认证元数据。mTLS 证明网关身份，无法防止已失陷的网关谎报其范围内的 Key 标识。
- 共用 Gateway Key 的客户端共享绑定和审计身份，无法仅凭该 Key 区分具体 Agent。

### Confirmation

采用范围为首版 MVP。实测结果、未覆盖的部署条件与迁移限制见[验证记录](../validation.md)。

- 同一把 Gateway Key 的两个客户端使用同一绑定。伪造身份头不能改变选择结果。
- 两个网关存在同名 Key 时分别解析。未登记、已停用、归属冲突或试图跨用户绑定时拒绝使用个人凭据。
- 换钥保留逻辑标识后，旧值被拒绝，新值沿用绑定。更换 OIDC 签发方后，同邮箱账户不能继承原绑定。

## Pros and Cons of the Options

### 将 Gateway Key 明文交给 cred-broker 再次验证

可自行识别密钥。代价是扩大秘密暴露范围，并增加撤销同步和重复认证。

### 为每个 Agent 注册身份并维护凭据绑定

支持逐个 Agent 授权和审计。需要独立的可信身份来源及生命周期管理，当前需求用不同 Gateway Key 即可满足。

### 使用网关认证后的逻辑 Key 标识

日常调用不传递 Gateway Key 明文，轮换也能保留绑定。接入方需要在发钥时提供受保护的稳定标识，并维护归属。

## More Information

[ADR-0001 · 独立凭据服务](0001-gateway-independent-credential-broker.md) · [Agentgateway 登记方式](../design/integrations/agentgateway.md)
