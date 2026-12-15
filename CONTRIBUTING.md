# 贡献与发布

## 提交修改

先阅读[架构与调用边界](docs/design/architecture.md)。为修复的问题添加能复现的用例。PR 请说明行为变化、受影响的存储组合、升级方法和已执行的测试。安全问题按 [SECURITY.md](SECURITY.md) 私下报告。

| 要改的行为 | 代码和示例 |
| --- | --- |
| 归属、绑定、授权和审计 | [internal/broker](internal/broker/)，运行时入口为 `Broker.Check` |
| 网关协议和认证头注入 | [internal/agentgateway](internal/agentgateway/) 将 ExtMCP 请求映射成 `broker.Call`，再将决定转成网关指令。[接入示例](examples/agentgateway/) |
| 密钥读写与销毁 | [加密文件](internal/filestore/) 和 [OpenBao](internal/openbao/) 实现同一 `broker.SecretStore`。[OpenBao 示例](examples/openbao/) |
| 登录、管理 API 和页面 | [internal/management](internal/management/) |
| 启动、配置与部署 | [cmd/cred-broker](cmd/cred-broker/) 组装上述组件。[Helm Chart](charts/cred-broker/) 只安装 Broker |

推荐在 Linux 上使用 go.mod 指定的 Go 版本、Python 3、Helm 3、Docker、OpenSSL 和 Bash。常规检查使用合成账号，不需要集群访问权。

```sh
go mod verify
go mod tidy -diff
python3 hack/notices.py --check
make test
make helm
make standalone
```

修改依赖或构建镜像时，运行 `python3 hack/notices.py`，核对运行时依赖的许可和声明后一起提交。涉及存储或授权流程时运行 `make integration`。登录、恢复和浏览器测试见 [验证命令](docs/testing.md)。运行脚本前核对环境，集群脚本会创建临时资源。无须在 PR 中粘贴 kubeconfig、真实用户标识、请求头、令牌或内部域名。

## 维护者发布步骤

1. 在干净检出中确认源码、许可证、第三方声明、Chart、静态页面、脚本、测试和工作流均已纳入 Git。核对历史、作者信息、截图、仓库公开范围和私下报告渠道。核对 Chart 的 `version` 和 `appVersion`，使用未发布过的同一版本号。
2. [CI](.github/workflows/ci.yml) 只有读取仓库的权限。它检查 Git 历史和当前目录、依赖、许可清单、测试、Chart、镜像、Go 已知漏洞和离线打包。CI 用本地镜像 ID 验证模板，仅发布流程使用仓库返回的镜像摘要。
3. 确认默认分支可信，并允许 GitHub Actions 写入 Packages。在默认分支手动运行 [Release](.github/workflows/release.yml)，输入如 `0.1.0` 的版本号。该工作流重新执行检查，发布通过检查的 Linux amd64 镜像到 `ghcr.io/<小写仓库所有者>/cred-broker:<版本>`，使用自动提供的 `GITHUB_TOKEN`。工作流不会创建 Git 标签或修改包的可见性。
4. 首次发布时检查 GitHub Packages 的可见性。公开镜像前先核对内容和访问策略，参见 [GitHub 包可见性设置](https://docs.github.com/en/packages/learn-github-packages/configuring-a-packages-access-control-and-visibility)。发布为 Public 后不能切回 Private。用无凭据环境验证按摘要拉取。
5. 下载该次运行的 `cred-broker-<版本>` 制品，解压后执行 `sha256sum -c SHA256SUMS`。检查 Chart 默认镜像与工作流摘要一致，核对 CycloneDX SBOM。先按[安装说明](charts/cred-broker/README.md)在独立环境验证安装、持久化重启、升级和卸载，再将核验过的 Chart 包、SBOM 和校验文件提供给用户。
6. 在实际通过 Release 工作流的提交上创建 `v<版本>` 标签。参照[发布说明](docs/releases/v0.1.0.md)起草 GitHub Release，上传同一次运行的 Chart、SBOM 和 SHA256SUMS。预览版标为 Pre-release。核对公开下载与 README 安装命令，确认镜像可以匿名拉取。
7. 将已验收的预览版转为正式版时，保留原标签、镜像和附件，更新发布说明，取消 Pre-release 并设为 Latest。同步更新变更日志和安装文档，再核对公开下载与校验和。若需更换发布物，使用新版本号。
