# 手动安装 MiniMax OAuth

从 Release 下载或自行构建动态库，任选一种。后续的安装和启用步骤相同。

## 从 Release 手动安装

从 [Releases](https://github.com/enihsyou/cpa-minimax-oauth/releases) 下载匹配 CPA 平台的 ZIP 和同一版本的 `checksums.txt`。支持 Linux、macOS 和 Windows 的 AMD64、ARM64。安装预发布版时也可用这个方法。

以 Linux AMD64 为例，在下载目录执行以下命令（将 `<版本号>` 换成实际下载的版本，不带前缀 `v`），然后[安装动态库](#安装动态库)。

```bash
VERSION="<版本号>"
ZIP="cpa-minimax-oauth_${VERSION}_linux_amd64.zip"
grep -F "  $ZIP" checksums.txt | sha256sum --check - && unzip "$ZIP" -d dist
```

## 从源码构建

已在 CPA v8.1.32 验证。插件是加载到 CPA 进程中的动态库，操作系统、CPU 架构和运行库需要与 **CPA 所在环境**匹配。用 Mac 管理 Linux 容器时，请为 Linux 构建。

准备 Go 1.26 或更新版本、Bash 和 C 编译器（GCC 或 Clang）。在源码根目录运行：

```bash
bash scripts/build.sh
```

构建脚本默认使用本机平台。Linux 产物是 `dist/cpa-minimax-oauth.so`，macOS 是 `dist/cpa-minimax-oauth.dylib`，Windows 是 `dist/cpa-minimax-oauth.dll`。跨平台编译还需要为 cgo 指定目标平台的 C 工具链。

## 安装动态库

以 Linux 新安装为例，假设 CPA 的插件目录是 `/opt/cliproxyapi/plugins`，运行 CPA 的用户需要能读取该目录和动态库。

```bash
PLUGIN_DIR=/opt/cliproxyapi/plugins
mkdir -p "$PLUGIN_DIR"
install -m 755 dist/cpa-minimax-oauth.so "$PLUGIN_DIR/cpa-minimax-oauth.so"
```

如果使用 Docker，把动态库放到宿主机挂载的插件目录里。例如 Compose 已配置 `./plugins:/CLIProxyAPI/plugins`，就把文件放在宿主机的 `./plugins/`，下一步的 `dir` 填容器内路径 `/CLIProxyAPI/plugins`。

## 启用插件

将以下内容合并到 CPA 的 `config.yaml`。已有 `plugins` 或 `configs` 时，保留其他插件的配置。

```yaml
plugins:
  enabled: true
  dir: /opt/cliproxyapi/plugins
  configs:
    cpa-minimax-oauth:
      enabled: true
      max-concurrency: 0
      show-credits: false
      show-credit-bar: false
      show-credit-details: false
      auto-checkin: true
      checkin-time: "01:00"
```

`max-concurrency` 控制每份凭证的并发推理请求数，默认值 `0` 不限制并发。设为正整数后，超过上限的请求排队等待。流式请求直到流结束才释放名额，签到和额度查询不占用名额。

默认隐藏积分。开启 `show-credits` 后，只列出有余额的免费和付费积分。[积分条和积分明细](quota.md#积分明细)可分别开启。

重启 CPA，确认插件列表里出现已启用的 `cpa-minimax-oauth`。如果没有出现，先检查 `dir` 指向的目录、动态库架构和 CPA 启动日志。

## 热更新插件（无需重启 CPA）

后续手动升级已启用的插件时，CPA v8 支持无感热替换，无需重启容器或进程，但需要同时满足两个条件：

1. **更换版本化文件名并移走旧文件**：将新动态库命名为带新版本号的文件（如 `cpa-minimax-oauth-v<版本号>.so`，放到对应的 `<插件目录>/<操作系统>/<架构>/` 目录中），同时删除或移走旧的 `.so`（例如改名为 `.bak`）。CPA 仅在检测到新旧插件文件路径不同时才会执行热替换；直接覆盖同名文件不会重新加载。
2. **修改 `config.yaml` 触发重载**：CPA 的文件监听器监听的是 `config.yaml` 而非插件目录本身。放好新动态库后，更新一次 `config.yaml`（例如修改插件配置旁的版本注释）即可触发重新扫描，CPA 会自动卸载旧版并加载新版。确认 CPA 日志中出现新版本的 `pluginhost: plugin registered` 即表示替换完成。

启用后，回到快速上手指南[登录 MiniMax](../README.md#登录-minimax)。
