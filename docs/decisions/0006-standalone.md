---
status: accepted
date: 2026-12-14
---

# Helm 默认提供单用户管理，网关注入显式接入

## 背景

首次安装应当能在空命名空间完成，不强制准备网关、身份服务、证书、持久卷或外部存储。真实调用仍按 [ADR-0001](0001-gateway-independent-credential-broker.md) 和 [ADR-0002](0002-identity-and-authorization.md) 执行网关认证、个人凭据选择和工具授权。

## 决策

- Helm 默认 `mode=standalone`。只开 HTTPS 8443，单一用户在页面上操作凭据和绑定。首次在空库预置 `local` 用户的示例 Key 标识与 `search` 目标。没有真实 Gateway Key、发钥权限、MCP 转发或可调用的取密接口。
- 每次进程启动生成自签证书和 32 字节随机登录口令，重置旧会话。通过 Pod exec 获取口令或导出公开证书，管理 API 沿用安全会话 Cookie 和跨站请求检查。只通过本机端口转发访问，限制 Pod exec 权限。
- 默认 `emptyDir` 存放 SQLite 和加密文件。临时主密钥存入独立的内存卷，与 Pod 同寿命。若 `persistence.enabled=true`，数据使用 PVC，可通过 `existingSecrets.master` 指定独立 Secret。否则由同一镜像的初始化容器对本实例的空 Secret 有条件写入随机主密钥并设为不可变。Helm 只保存空资源模板。初始化容器独占短时令牌，主容器只读挂载暂存主密钥的内存卷。
- `mode=integrated` 使用外部 OIDC、平台证书和网关 mTLS。直接运行程序而未指定模式时沿用集成模式。缺少配置不会退回单用户模式。SQLite 持久标记身份模式，历史 OIDC 实例和单用户实例须使用独立数据库。

## 影响

替换 Pod 会永久删除临时卷。开启持久化不会迁移原临时数据。自动管理持久化主密钥需要命名空间内的 RBAC 和 Kubernetes API 访问，卸载后保留 PVC 与主密钥 Secret，必须分开备份。外部后端与本地后端混用时必须持久化本地部分，避免丢失对应关系。

[安装与升级](../../charts/cred-broker/README.md) · [验证记录](../validation.md)
