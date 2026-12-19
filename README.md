# MiniMax OAuth for CLIProxyAPI

让 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)（CPA）用独立的 MiniMax Code 会话调用 M4、DeepSeek Flash 等模型。客户端只需连接网关，CPA 负责统计请求、保存凭证和自动续期。你可以在 CPA 或 Oh My CPA 里查看 M Plan / Token Plan 的 5 小时额度、周额度和签到积分。

这个 Fork 源自 [ThomasJLasky/cpa-minimax-code](https://github.com/ThomasJLasky/cpa-minimax-code)。如果你已经在用原版或其他 MiniMax 插件，请先看[迁移说明](#从已有渠道迁移)。首次使用可以直接看[安装](#安装)。

## 为什么用 OAuth

同一个 M Plan 账号，通过订阅 API Key 调用时，MiniMax 网页上的来源是「订阅 API 调用」。用这个插件转发的 DeepSeek Flash 和 M3.1 Flash 请求，实测记在「MiniMax Code」名下，同时也能在 CPA 查到。

来源会影响部分模型的[错峰优惠](https://platform.minimax.cn/docs/m-plan/off-peak-offer)。插件负责登录和转发，具体使用套餐额度还是积分、享受什么折扣，由 MiniMax 按账号、模型和时段结算。

## 与原版的区别

对照的是[原版 v0.6.1](https://github.com/ThomasJLasky/cpa-minimax-code/tree/b50bf092e70b96b58fd6d96db951a7be36f07225)。设备码登录、OAuth 续期、Anthropic Messages 转发和每日签到均沿用原作者的实现。

| 功能 | 原版 v0.6.1 | 本 Fork |
| --- | --- | --- |
| 额度 | 签到积分 | 增加个人套餐档位、5 小时和每周剩余额度及重置时间。积分批次不完整时隐藏合计 |
| 模型 | 支持到 M3.1 Flash | 持续跟进 MiniMax Code 的新模型，例如 M4 和 DeepSeek Flash |
| 客户端模型名 | `mm-*` 别名 | 与订阅 API Key 渠道一致，见[模型表](#模型) |
| OAuth 入口与凭证 | Provider 为 `minimax-code`，默认文件名难以区分账号 | 显示为 MiniMax，Provider 为 `minimax`，新文件名可包含账号和套餐 |
| 自动签到 | 默认运行 | 可开关、可设置每日签到时间，单个账号出错时只重试该账号 |
| 手动签到 | 可从匿名控制台触发 | 仅允许通过管理密钥触发 |
| 续期失败处理 | 根据上游错误判断是否需要登录 | 限制 OAuth 请求耗时，避免把代理错误页误判为凭证失效 |

## 安装

### 插件商店

本 Fork 的 [registry.json](registry.json) 合入 `main` 并发布首个正式版后，可在 CPA 的 `plugins.store-sources` 中追加以下地址。若 [Releases](https://github.com/enihsyou/cpa-minimax-code/releases) 还没有正式版，请先从源码构建。

```yaml
plugins:
  enabled: true
  store-sources:
    - "https://raw.githubusercontent.com/enihsyou/cpa-minimax-code/main/registry.json"
```

刷新商店，搜索 **MiniMax OAuth**，确认仓库是 `enihsyou/cpa-minimax-code` 再安装。原版与本 Fork 使用相同的插件 ID，避免同时订阅两份同名插件。安装完成后，直接跳到[登录 MiniMax](#4-登录-minimax)。

### 从 Release 手动安装

从 [Releases](https://github.com/enihsyou/cpa-minimax-code/releases) 下载匹配 CPA 平台的 ZIP 和同一版本的 `checksums.txt`。支持 Linux 和 macOS 的 AMD64、ARM64，以及 Windows AMD64。安装预发布版时也可用这个方法。

以 Linux AMD64 为例，在下载目录执行以下命令（将示例版本号换成下载的版本），再按下文第 2 步安装。

```bash
VERSION=0.7.0
ZIP="minimax-code_${VERSION}_linux_amd64.zip"
grep -F "  $ZIP" checksums.txt | sha256sum --check - && unzip "$ZIP" -d dist
```

### 从源码安装

已在 CPA v8.1.31 验证。插件是加载到 CPA 进程中的动态库，操作系统、CPU 架构和运行库需要与 **CPA 所在环境**匹配。用 Mac 管理 Linux 容器时，请为 Linux 构建。

### 1. 构建动态库

准备 Go 1.24 或更新版本、Bash 和 C 编译器（GCC 或 Clang）。在源码根目录运行：

```bash
bash scripts/build.sh
```

构建脚本默认使用本机平台。Linux 产物是 `dist/minimax-code.so`，macOS 是 `dist/minimax-code.dylib`，Windows 是 `dist/minimax-code.dll`。跨平台编译还需要为 cgo 指定目标平台的 C 工具链。

### 2. 放入 CPA 插件目录

以 Linux 新安装为例，假设 CPA 的插件目录是 `/opt/cliproxyapi/plugins`，运行 CPA 的用户需要能读取该目录和动态库。

```bash
PLUGIN_DIR=/opt/cliproxyapi/plugins
mkdir -p "$PLUGIN_DIR"
install -m 755 dist/minimax-code.so "$PLUGIN_DIR/minimax-code.so"
```

如果使用 Docker，把动态库放到宿主机挂载的插件目录里。例如 Compose 已配置 `./plugins:/CLIProxyAPI/plugins`，就把文件放在宿主机的 `./plugins/`，下一步的 `dir` 填容器内路径 `/CLIProxyAPI/plugins`。

### 3. 启用插件

将以下内容合并到 CPA 的 `config.yaml`。已有 `plugins` 或 `configs` 时，保留其他插件的配置。

```yaml
plugins:
  enabled: true
  dir: /opt/cliproxyapi/plugins
  configs:
    minimax-code:
      enabled: true
      region: cn
      auto-checkin: true
      checkin-time: "10:00"
```

重启 CPA，确认插件列表里出现已启用的 `minimax-code`。如果没有出现，先检查 `dir` 指向的目录、动态库架构和 CPA 启动日志。

### 4. 登录 MiniMax

在 CPA 管理面板的 **OAuth 登录 → MiniMax** 发起登录，按提示打开验证页面并完成设备授权。国内站使用 `cn`，国际站使用 `global`。授权完成后，在凭证列表中确认 `minimax` 账号处于启用状态。

网关可以独立登录，无需在服务器上安装 MiniMax Code。请勿从电脑复制 MCode 的令牌给网关共用，刷新令牌轮换时，另一个客户端可能失去登录态。

### 5. 验证请求

下面以本机 CPA 为例。先将 **CPA 客户端密钥**放入环境变量 `CPA_API_KEY`。管理密钥仅用于管理接口，MiniMax 的 OAuth 令牌由网关保管。

```bash
export CPA_URL=http://127.0.0.1:8317
curl -fsS "$CPA_URL/v1/messages" \
  -H "x-api-key: ${CPA_API_KEY:?请先设置 CPA_API_KEY}" \
  -H "anthropic-version: 2023-06-01" \
  -H "Content-Type: application/json" \
  -d '{"model":"MiniMax-M3.1-Flash","max_tokens":256,"messages":[{"role":"user","content":"Reply OK"}]}'
```

收到消息后，检查 CPA 里对应 OAuth 凭证的成功请求数是否增加。如果同一模型有多个渠道，也可以在 MiniMax 官网核对来源。用量明细通常延迟几分钟，导出的 CSV 用 `-` 表示网页上的「订阅 API 调用」，「MiniMax Code」则保留原名。

接入 MCode 时，添加自定义 Provider，协议选 **Anthropic Messages**，填入 CPA 的基础地址和客户端密钥，再添加下表中的模型 ID。Claude Code 可沿用上面的环境变量：

```bash
ANTHROPIC_BASE_URL="$CPA_URL" ANTHROPIC_AUTH_TOKEN="$CPA_API_KEY" \
  claude --model MiniMax-M3.1-Flash
```

## 从已有渠道迁移

**插件 ID 仍是 `minimax-code`，Provider 和 OAuth 凭证的 `type` 已改为 `minimax`。** 这两个名字分别用于加载插件和选择凭证。

迁移前备份 CPA 配置、原动态库和凭证，备份放在插件和凭证扫描目录之外。先停用旧插件，再替换动态库。CPA 也会扫描平台子目录，例如 `plugins/linux/amd64/`。如果原版装在这里，请在原位置替换，避免插件目录里同时留下两个版本。

- **从原版 OAuth 插件迁移**。最简单的办法是停用旧凭证，安装后重新登录。要保留现有会话，可在 CPA 停止时把原版 OAuth 凭证 JSON 的 `"type": "minimax-code"` 改为 `"type": "minimax"`，文件名和令牌保持原样。客户端里的 `mm-*` 别名按下表更新。
- **在 OAuth 页面添加过 MiniMax API Key**。像 `cpa-minimax` 这样的插件借用 CPA 的 OAuth 入口录入订阅 API Key，实际请求仍使用这把密钥。先停用占用 `minimax` 的旧插件和对应的 API Key 凭证，再通过本插件完成设备授权。
- **在 CPA 的「API 提供商」中配置过 API Key**。一把密钥可以提供多个模型。若要让同名模型只走 OAuth，请移除旧渠道中重叠的模型映射。其他模型仍要使用这把密钥时，保留该渠道。整条渠道都迁走后再停用它。

如果迁移后缺少模型，请检查 `oauth.excluded-models.minimax`。例如，旧的 `minimax-m2*` 规则会隐藏 M2.7 系列。

重新启用插件后，用下面的命令检查实际加载的版本。返回的 `version` 应与构建脚本打印的版本一致，`checkin.auto_checkin` 应与配置一致。

```bash
curl -fsS -H "Authorization: Bearer $CPA_MANAGEMENT_KEY" http://127.0.0.1:8317/v0/management/status
```

## 模型

以下是插件向 CPA 声明的 Token 上限。客户端的默认上下文窗口可能更小，实际可用额度以账号和模型权限为准。

| 客户端模型 ID | 原版别名 | 上下文 | 最大输出 |
| --- | --- | ---: | ---: |
| `MiniMax-M4` | — | 1,000,000 | 262,144 |
| `DeepSeek-V4.1-Flash-1217` | — | 1,000,000 | 393,216 |
| `MiniMax-M3.1-Flash` | `mm-m3.1-flash` | 1,000,000 | 512,000 |
| `MiniMax-M3` | `mm-m3` | 1,000,000 | 512,000 |
| `MiniMax-M2.7` | `mm-m2.7` | 204,800 | 131,072 |
| `MiniMax-M2.7-highspeed` | `mm-m2.7-highspeed` | 204,800 | 131,072 |

插件把 `DeepSeek-V4.1-Flash-1217` 映射为 MiniMax Code 使用的 `DeepSeek-Flash`。如果上游返回了其他模型，插件会拒绝响应，并在日志中记录 `upstream switched model`，避免默默使用替代模型。

通过 ACP 使用 MCode 时，如果能选模型却看不到上下文窗口或思考强度，请检查 `~/.minimax/config.yaml` 中自定义模型的 `contextWindowOptions` 和 `thinking.effortOptions`。只填 `limit.context` 会固定窗口大小。

## 额度与签到

在 CPA 或 Oh My CPA 的凭证页刷新额度，可查看个人套餐和积分。套餐与积分独立查询，缺少其中一项时仍会显示另一项。积分按未过期批次汇总，最多读取 100 批，明细不完整时省略合计。

自动签到默认开启，每天北京时间 10:00 执行。在 CPA 插件设置中修改 `checkin-time` 即可调整时间，例如填 `"08:30"`。使用 24 小时制，时间按北京时间计算，与服务器时区无关。关闭 `auto-checkin` 后仍可手动签到，OAuth 凭据由 CPA 独立续期。

到点后，插件为已启用的账号签到，全部完成就等到次日。遇到网络错误等临时故障，20 分钟后重试失败的账号。没有可用账号时也会在 20 分钟后再查一次。

如果启动时已过签到时间，插件会等 20 秒让 CPA 加载凭据，再补签一次。当天的完成记录只保存在内存中，重启后再次提交时，MiniMax 会返回「已签到」。签到只领取积分，不会触发重置卡领取。

| 入口 | 用途 |
| --- | --- |
| `POST /v0/management/checkin` | 使用 CPA 管理密钥为全部启用账号签到 |

凭证文件保存在 CPA 的 `oauth.auth-dir` 下，新文件名可能包含账号 ID、昵称和套餐，分享日志或截图前请遮盖这些信息。

## 开发与验证

```bash
go test -race -count=1 ./...
go vet ./...
bash scripts/build.sh --package
```

打包需要 Python 3，产物和校验和位于 `dist/`。模型映射见 [models.go](models.go)，套餐查询见 [subscription.go](subscription.go)，签到调度见 [checkin.go](checkin.go)。[testharness](testharness/) 是独立调试工具，部分命令会读取本机 MCode 凭证，请使用隔离的测试账号。

## 发布新版本

[Release 工作流](.github/workflows/release.yml) 从 Git 标签读取版本，自动写入插件和 ZIP 文件名。无需手改 Go 源码。本地构建默认使用 `0.0.0-dev`，可用 `VERSION=0.7.0 bash scripts/build.sh --package` 指定版本。

- **试打包**：工作流合入默认分支后，进入 GitHub 的 Actions → Release → Run workflow，选中待测分支。手动运行只生成 `release-assets` 构建产物，不打标签、不发布。
- **预发布**：推送形如 `v0.7.0-rc.1` 的标签，生成 GitHub Pre-release。也支持 `alpha.N` 和 `beta.N`。预发布版不会被标为 Latest。
- **正式发布**：在准备发布的提交上创建并推送 `vX.Y.Z` 标签。下面以 `v0.7.0` 为例。

```bash
git tag -a v0.7.0 -m "MiniMax OAuth v0.7.0"
git push origin refs/tags/v0.7.0
```

工作流先运行静态检查和竞态测试，再构建五个平台的动态库，逐包检查文件名、内容、系统和架构。全部通过后才创建 Release，附带自动生成的更新说明、五个 ZIP 和一份 `checksums.txt`。发布使用 GitHub 自带的 `GITHUB_TOKEN`，仅发布任务需要仓库内容写权限。

## 免责声明

**本项目是第三方非官方工具，与 MiniMax、Anthropic、CLIProxyAPI 官方均无任何关联、背书或支持关系。**

1. **仅供个人学习与研究**。它复用**你自己**账号的登录态，请勿用于任何商业用途、代运营或对外提供服务。
2. **共享 / 转售 / 多人拼车额度存在风控与封号风险**，后果由使用者自行承担。请遵守 [MiniMax 服务条款](https://www.minimax.io/terms) 及你所在地区的法律法规。
3. **走的是客户端内部路由**（`/mavis/api/v1/llm/v1/messages` 等），不是公开 API。上游随时可能改版、限流或封禁，导致插件失效；作者不承诺可用性与兼容性。
4. **按「现状」提供，不附带任何明示或暗示的担保**（包括但不限于适销性、特定用途适用性、不侵权）。因使用本软件造成的任何直接或间接损失（含额度损失、账号受限、数据损坏），作者不承担责任。
5. **不要把你的 `auth/*.json`、`~/.minimax` 目录或任何令牌提交到公开仓库**。提交前请检查暂存区，尤其是 JSON 凭证和配置文件。
6. 如果你 fork 或二次分发，请保留本免责声明，并自行承担合规责任。

**下载或使用即表示你已阅读、理解并同意上述条款。** 如果你不同意，请不要使用本软件。

## License

[MIT](LICENSE) © 2026 ThomasJLasky
