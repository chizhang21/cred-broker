---
status: accepted
date: 2026-12-14
updated: 2026-12-16
---

# Helm 默认使用本地口令，两种登录方式共用网关检查

## 背景

首次安装应当能在空命名空间完成，不强制准备网关、身份服务、证书、持久卷或外部存储。真实调用仍按 [ADR-0001](0001-gateway-independent-credential-broker.md) 和 [ADR-0002](0002-identity-and-authorization.md) 执行网关认证、个人凭据选择和工具授权。

## 决策

- Helm 默认 `mode=local`。首次在空库只创建本地用户。通过管理 HTTPS 8443 登录，平台在核实 Gateway Key 归属后用 `provision` 登记可信网关、目标和 Key 标识。撤销时使用 `revoke`，登记和撤销均限平台执行。口令持有者不能自行认领其他标识。
- 两种登录方式都使用 mTLS 9443 执行网关检查。默认安装的服务端证书和客户端 CA 可以在安装后挂载。本地登录模式每次新握手都重新读取，缺少文件或证书验证失败时拒绝连接。连接的 URI SAN 必须匹配已登记网关。管理端就绪并不代表已接入网关。
- 每次进程启动生成自签证书和 32 字节随机登录口令，重置旧会话。通过 Pod exec 获取口令或导出公开证书，管理 API 沿用安全会话 Cookie 和跨站请求检查。只通过本机端口转发访问，限制 Pod exec 权限。
- 默认 `emptyDir` 存放 SQLite 和加密文件。临时主密钥存入独立的内存卷，与 Pod 同寿命。文件后端若 `persistence.enabled=true`，数据使用 PVC，可通过 `existingSecrets.master` 指定独立 Secret。否则由同一镜像的初始化容器对本实例的空 Secret 有条件写入随机主密钥并设为不可变。Helm 只保存空资源模板。初始化容器独占短时令牌，主容器只读挂载暂存主密钥的内存卷。
- `mode=oidc` 在启动时要求外部 OIDC 和平台证书。直接运行程序未指定模式时仍使用 OIDC。SQLite 持久标记身份模式。两种身份模式须使用独立数据库。本地口令要求 SQLite，可以选择文件库或 OpenBao。OIDC 可独立选择元数据库和密钥库。
- 兼容 v0.1.0 的旧配置名 `standalone` 和 `integrated`。升级保留单用户示例数据并停用旧示例 Key。原目标 `search` 保留，真实接入须使用新目标，不自动转移原有授权。

## 影响

替换 Pod 会永久删除临时卷。开启持久化不会迁移原临时数据。自动管理持久化主密钥需要命名空间内的 RBAC 和 Kubernetes API 访问，卸载后保留 PVC 与主密钥 Secret，必须分开备份。外部后端与本地后端混用时必须持久化本地部分，避免丢失对应关系。

[安装与升级](../../charts/cred-broker/README.md) · [验证记录](../validation.md)
