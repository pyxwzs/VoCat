# VoCat 原生 fnOS 安装包

本包封装本仓库 Release 发布的静态二进制，并独立编译一个加速更新助手；不使用 Docker，不修改打包进去的 VoCat 二进制。FPK 的 manifest 版本固定为 1.0.0，实际程序版本以 VoCat 网页为准。

## 安装

构建和更新需要先在本仓库发布对应版本的二进制及 SHA256SUMS。

在 fnOS 应用中心选择手动安装，上传与 NAS 架构匹配的安装包：

- `VoCat-arm64.fpk`：ARM64 NAS。
- `VoCat-amd64.fpk`：Intel / AMD x86-64 NAS。

安装向导中设置 `admin` 的密码，启动应用后点击桌面 VoCat 图标；默认由独立助手监听 HTTP 7575 端口，VoCat 仅监听本机 127.0.0.1:17575。请确保端口没有被已有进程占用。

已有手动安装需要先备份、停止并迁移。为避免上游自更新误更新旧路径，检测到 `/opt/vocat/bin/vocat` 或 `/etc/init.d/vocat` 时安装会拒绝继续。不要同时运行旧服务和 FPK 服务。现有数据库的迁移应在两边服务都停止后进行，并保留备份。

## 数据和服务

数据库位于 `/var/apps/vocat/var/vocat.db`（fnOS 的持久化 var 目录），程序位于 `/var/apps/vocat/target/bin/vocat`。初始密码通过标准输入初始化，不写入打包文件或 systemd 单元。

飞牛启停脚本创建独立的运行时 systemd 单元 `vocat-fpk.service`。VoCat 通过 `VOCAT_SYSTEMD_UNIT` 重启同一单元，因此网页更新后仍由飞牛管理状态。系统重启后由 fnOS 的应用启动流程重新创建单元；无需额外 enable 服务。

日志查看：

```bash
journalctl -u vocat-fpk.service -n 100 --no-pager
```

网页的“检查更新”及后续确认操作由独立助手接管。助手固定从 pyxwzs/VoCat 的正式 Release 更新，可在「系统设置 → 系统信息」填写 HTTPS 镜像站并点击「保存镜像站」，检查 API、二进制和 SHA256SUMS 使用同一地址，保留下载大小、SHA256、可执行文件校验和备份替换逻辑。助手不会被 VoCat 二进制更新覆盖。镜像不可用时报告失败，不静默切换直连。更新后需重新登录。它不是无人值守定时升级。FPK 重新安装/升级时会保留当前已安装二进制，避免覆盖网页更新后的版本。卸载时是否保留数据以 fnOS 的卸载选项为准。

原生服务以 root 运行以匹配串口、QMI、路由和网络功能的权限要求。本包不安装内核模块，也不自动安装 qmicli / pcscd 等主机组件；相关功能依赖 fnOS 自带或已配置的驱动与工具。不能以程序启动成功代替硬件功能验证。

## FN Connect

已注册飞牛标准端口应用入口（HTTP 7575），未硬编码局域网 IP。需要在目标 fnOS 上通过 FN Connect 登录后点击图标，验证页面、登录、API 和实时连接是否能正常使用。

本包未声明已经验证的 FN Connect 兼容性，也未注册统一网关。统一网关要求 Unix Socket 和前缀路由适配；上游目前使用根路径 API 和页面资源，不能只填写 gatewayPrefix 就宣称完成适配。如果端口入口不能通过目标系统的 FN Connect 访问，需要进一步接入代理或适配上游。

## 重建

安装官方 fnpack 1.2.3 后，在仓库根目录运行：

```bash
python3 scripts/build-fnos.py --fnpack /path/to/fnpack --tag v0.3.36
```

可加 `--arch arm64` 或 `--arch amd64` 仅生成一个架构。输出位于 `build/fnos-output/`。构建脚本下载本仓库发布的 SHA256SUMS，校验二进制、ELF 架构及静态链接，校验 JSON 和 shell 语法，调用 fnpack，再反向校验包内二进制。

已完成本地打包和归档检查；安装、设备识别、网页更新重启、数据保留及 FN Connect 均需要真实 fnOS 验证。原始许可证随包保存在 `licenses/`。

## GitHub Actions 打包

运行 `release-binaries` 工作流会打包 AMD64 和 ARM64 的 FPK，可以从工作流的 `fnos-packages` 下载。推送发布标签时，两种架构的安装包和 SHA-256 文件也会附加到 GitHub Release。

## 旧版网页升级测试包

使用 `python3 scripts/build-fnos.py --tag v0.3.35 --upgrade-test --fnpack /path/to/fnpack` 生成独立的 `vocat-upgrade-test` 应用。内置仓库发布的 v0.3.35 二进制，默认直连 GitHub，可在网页选择镜像站。测试包继续使用 7575 端口，必须先停止正式应用以免端口和模组占用冲突。

测试包有自己的数据库与 `vocat-upgrade-test.service`，不会复用正式应用的数据。安装后设置独立管理员密码，从测试应用图标进入网页，确认版本为 0.3.35，再检查更新并执行升级。完成后重新登录，确认网页显示新版。测试应用的升级不会升级正式应用的二进制。

## 持续加速更新

助手 `fnos-update-proxy` 接管两个更新 API，其余 HTTP / WebSocket / SSE 请求转发给本机 VoCat 服务。外部仍使用 7575 端口，数据库位置不变。更新请求必须有有效的管理员浏览器会话；执行更新还要求有效 CSRF token。助手不接受 API Bearer token，避免只读 token 获得更新权限。会话 Cookie 不发送到 GitHub 或镜像站。

`vocat-fpk-helper.service` 负责入口和更新，`vocat-fpk.service` 负责VoCat 后端；网页更新只重启后端，下一次更新继续由助手处理。可用 `journalctl -u vocat-fpk-helper.service` 查看下载与转发日志。FN Connect 的外部 HTTPS 仍由飞牛处理；请勿在 VoCat 内启用其独立的“自签名 HTTPS”模式，该模式与当前 HTTP 反向代理入口不兼容。VoCat 未来若修改登录机制或更新 API，助手需要重新适配。
