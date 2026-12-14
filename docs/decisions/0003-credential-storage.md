---
status: accepted
date: 2026-12-12
---

# 用 PostgreSQL 保存绑定，用可替换的 SecretStore 保存密钥

2026-12-14 更新见 [ADR-0005](0005-embedded-storage.md)。新装默认使用 SQLite 和加密文件，保留本决策的凭据生命周期约束。

## Context and Problem Statement

cred-broker 需要按已登记的 Gateway Key 标识、目标和操作查询绑定，同时保护个人 Tool Key。用户可以管理多把密钥，管理 API 的查询结果只显示名称、状态等元数据。如何让授权查询、凭据轮换和删除各自有明确的存储语义？

## Decision Drivers

- 并发修改绑定时，数据库能保证同一选择条件至多有一条生效记录。
- 业务库、配置文件和审计记录中不保存 Tool Key 明文。
- 复用成熟的密钥保管能力。首版只运行一种密钥存储实现。

## Considered Options

1. 在 Kubernetes Secret 中逐份保存凭据
2. 在 PostgreSQL 中自行管理密文
3. 使用 PostgreSQL 和单个 SecretStore 后端

## Decision Outcome

选择方案 3。PostgreSQL 负责关系约束和事务，首个 `SecretStore` 实现使用 [OpenBao KV v2](https://openbao.org/docs/secrets/kv/kv-v2/)。

| 保存位置 | 数据 |
| --- | --- |
| PostgreSQL | 身份关联、可信目标、凭据所有者、绑定、状态、版本引用和不含密钥的审计记录 |
| OpenBao | 个人 Tool Key。每次录入或轮换使用新的不透明引用，读取时定位到确定的版本 |

`SecretStore` 只暴露写入、按引用读取和清理操作。引用由服务端生成，客户端不能提交存储路径。实现随服务构建，部署时选择一个后端。首版不支持多后端路由或在线迁移。已有数据时，更换后端需要另行迁移和验证。

### Consequences

- **轮换**时先写入新密钥，再以当前版本为条件提交数据库引用变更。提交失败时不覆盖已生效的引用。提交结果未知时先核实状态，再清理确认无人引用的版本。
- **停用**以数据库事务提交为界，之后开始的授权检查必须拒绝。轮换提交后开始的检查只使用新版本。提交前已选中旧版本的在途请求，若仍能取密且审计写入成功，可能使用旧值完成。旧版本已清理时拒绝该请求。紧急作废还需在上游撤销密钥。
- **删除**先停用，再清理存储。失败时保留待清理状态并重试。OpenBao 的[软删除和销毁](https://openbao.org/docs/secrets/kv/kv-v2/#deleting-and-destroying-data)语义不同。仅在存储确认相关密钥版本已销毁后报告销毁完成。
- **权限**按用途配置。运行时只读，管理端负责写入和清理。若两者共用进程和工作负载身份，进程拥有合并后的权限。需要强隔离时再将两者分开部署并分别授予存储权限。

### Confirmation

采用范围为首版 MVP。实测结果、未覆盖的部署条件与迁移限制见[验证记录](../validation.md)。

- 两次并发轮换只能有一次按同一旧版本提交成功。写入失败、提交冲突或提交结果未知时，任何仍被引用的密钥均不会被清理。
- 停用后即使存储清理失败，新的授权检查也会拒绝。当前版本不可读时不得自动改用其他版本。
- 用模拟存储替换 OpenBao，绑定和授权用例不变。数据库、API 查询结果和审计记录中均找不到测试密钥。

## Pros and Cons of the Options

### 在 Kubernetes Secret 中逐份保存凭据

可复用集群现有机制。用户自助管理会增加 Kubernetes API 读写和授权工作，跨用户的绑定查询仍需业务数据模型。

### 在 PostgreSQL 中自行管理密文

密文与绑定可在同一事务提交。团队需要承担加密密钥的保管、轮换和访问隔离。

### 使用 PostgreSQL 和单个 SecretStore 后端

可复用数据库约束和密钥存储的访问控制。两个系统没有共同事务，需要处理未完成的写入和清理。

## More Information

- [ADR-0001 · 独立凭据服务](0001-gateway-independent-credential-broker.md)
- [ADR-0002 · 身份关联与凭据使用授权](0002-identity-and-authorization.md)
