# MiniMax OAuth for CLIProxyAPI

让 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)（CPA）用独立的 MiniMax Code 会话调用 M4、DeepSeek Flash 等模型。客户端只需连接网关，CPA 负责统计请求、保存凭证和自动续期。你可以在 CPA 或 Oh My CPA 里查看 M Plan / Token Plan 的 5 小时额度、周额度和签到积分。

本插件主要面向 M Plan 和 Token Plan 订阅用户。仅使用免费积分的账号也可以登录。想在多个平台之间切换免费模型，可以看看 [OMC Free Tier](https://github.com/leoTang1019/omc-free-tier)。

这个 Fork 源自 [ThomasJLasky/cpa-minimax-code](https://github.com/ThomasJLasky/cpa-minimax-code)。如果你已经在用原版或其他 MiniMax 插件，请先看[迁移说明](#从已有渠道迁移)。首次使用可以直接看[安装](#安装)。

## 为什么用 OAuth

同一个 M Plan 账号，通过订阅 API Key 调用时，MiniMax 网页上的来源是「订阅 API 调用」。用这个插件转发的 DeepSeek Flash 和 M3.1 Flash 请求，实测记在「MiniMax Code」名下，同时也能在 CPA 查到。

来源会影响部分模型的[错峰优惠](https://platform.minimax.cn/docs/m-plan/off-peak-offer)。插件负责登录和转发，具体使用套餐额度还是积分、享受什么折扣，由 MiniMax 按账号、模型和时段结算。

## 与原版的区别

对照的是[原版 v0.6.1](https://github.com/ThomasJLasky/cpa-minimax-code/tree/b50bf092e70b96b58fd6d96db951a7be36f07225)。设备码登录、OAuth 续期、Anthropic Messages 转发和每日签到均沿用原作者的实现。

| 功能 | 原版 v0.6.1 | 本 Fork |
| --- | --- | --- |
| 额度 | 签到积分 | 显示套餐档位、到期日、5 小时和周额度及免费和付费积分 |
| 模型 | 支持到 M3.1 Flash | 按账号发现新模型和思考强度，内置 M4、DeepSeek Flash 等模型的映射 |
| 客户端模型名 | `mm-*` 别名 | 与订阅 API Key 渠道一致，见[模型表](#模型) |
| OAuth 入口与凭证 | Provider 为 `minimax-code`，默认文件名难以区分账号 | 国内站和国际站分别登录，凭证 Provider 为 `minimax`，新文件名可包含账号和套餐 |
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

刷新商店，搜索 **MiniMax OAuth**，确认仓库是 `enihsyou/cpa-minimax-code` 再安装。本 Fork 的插件 ID 是 `cpa-minimax-oauth`，原版为 `minimax-code`。已安装原版或 `cpa-minimax` 时，请先[停用旧插件](#从已有渠道迁移)。首次安装后可直接跳到[登录 MiniMax](#4-登录-minimax)。

### 从 Release 手动安装

从 [Releases](https://github.com/enihsyou/cpa-minimax-code/releases) 下载匹配 CPA 平台的 ZIP 和同一版本的 `checksums.txt`。支持 Linux 和 macOS 的 AMD64、ARM64，以及 Windows AMD64。安装预发布版时也可用这个方法。

以 Linux AMD64 为例，在下载目录执行以下命令（将示例版本号换成下载的版本），再按下文第 2 步安装。

```bash
VERSION=0.7.0
ZIP="cpa-minimax-oauth_${VERSION}_linux_amd64.zip"
grep -F "  $ZIP" checksums.txt | sha256sum --check - && unzip "$ZIP" -d dist
```

### 从源码安装

已在 CPA v8.1.31 验证。插件是加载到 CPA 进程中的动态库，操作系统、CPU 架构和运行库需要与 **CPA 所在环境**匹配。用 Mac 管理 Linux 容器时，请为 Linux 构建。

### 1. 构建动态库

准备 Go 1.24 或更新版本、Bash 和 C 编译器（GCC 或 Clang）。在源码根目录运行：

```bash
bash scripts/build.sh
```

构建脚本默认使用本机平台。Linux 产物是 `dist/cpa-minimax-oauth.so`，macOS 是 `dist/cpa-minimax-oauth.dylib`，Windows 是 `dist/cpa-minimax-oauth.dll`。跨平台编译还需要为 cgo 指定目标平台的 C 工具链。

### 2. 放入 CPA 插件目录

以 Linux 新安装为例，假设 CPA 的插件目录是 `/opt/cliproxyapi/plugins`，运行 CPA 的用户需要能读取该目录和动态库。

```bash
PLUGIN_DIR=/opt/cliproxyapi/plugins
mkdir -p "$PLUGIN_DIR"
install -m 755 dist/cpa-minimax-oauth.so "$PLUGIN_DIR/cpa-minimax-oauth.so"
```

如果使用 Docker，把动态库放到宿主机挂载的插件目录里。例如 Compose 已配置 `./plugins:/CLIProxyAPI/plugins`，就把文件放在宿主机的 `./plugins/`，下一步的 `dir` 填容器内路径 `/CLIProxyAPI/plugins`。

### 3. 启用插件

将以下内容合并到 CPA 的 `config.yaml`。已有 `plugins` 或 `configs` 时，保留其他插件的配置。

```yaml
plugins:
  enabled: true
  dir: /opt/cliproxyapi/plugins
  configs:
    cpa-minimax-oauth:
      enabled: true
      max-concurrency: 2
      auto-checkin: true
      checkin-time: "10:00"
```

`max-concurrency` 控制每份凭证的并发推理请求数，默认同时处理 `2` 个请求，后续请求排队等待。显式设置为 `0` 可取消限制。流式请求直到流结束才释放名额，签到和额度查询不占用名额。

重启 CPA，确认插件列表里出现已启用的 `cpa-minimax-oauth`。如果没有出现，先检查 `dir` 指向的目录、动态库架构和 CPA 启动日志。

### 4. 登录 MiniMax

在 CPA 管理面板打开 **OAuth 登录**，国内站选 **MiniMax Code**（`minimax-code`），国际站选 **MiniMax Code Global**（`minimax-code-global`）。按提示打开验证页面并完成设备授权。授权完成后，在凭证列表中确认 `minimax` 账号处于启用状态。

网关可以独立登录，无需在服务器上安装 MiniMax Code。CPA 按凭证串行刷新令牌，同一网关里多个请求遇到 401 时可以复用已刷新的凭证。请勿从电脑复制 MCode 的令牌给网关共用，刷新令牌轮换时，另一个客户端可能失去登录态。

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

## 让 MiniMax Code 通过 CPA 调用模型

将 [MCode 配置示例](examples/mcode-config.yaml) 合并到 `~/.minimax/config.yaml`。已有 `custom_provider` 时，只把示例中的 `cpa` 加到它下面，保留其他提供商。使用 `--profile` 时，配置文件位于 `~/.minimax-<名称>/config.yaml`。

1. 把 `custom_provider.cpa.options.baseURL` 换成客户端能访问的 CPA 根地址，例如 `http://127.0.0.1:8317`。MCode 会自行拼接 `/v1/messages`。
2. 把 `apiKey` 占位符换成 **CPA 客户端密钥**。配置文件里会保存明文密钥，请勿将填好的文件提交到仓库。
3. 示例将 `defaultModel` 设为 `custom_provider:cpa/MiniMax-M3.1-Flash`。想保留原来的默认模型，可以略过这一行，启动时用 `-m` 指定本次会话的模型。

```bash
mcode provider list
mcode -m custom_provider:cpa/MiniMax-M3.1-Flash
```

在模型列表中选 **CPA** 下的模型。MCode 自带的 MiniMax 提供商仍可用，选中它的同名模型会直接请求 MiniMax。发一条消息后，在 CPA 中核对用量。

通过 T3 Code 的 ACP 使用时，修改配置后重新启动 MCode 会话。`limit.context` 设置默认窗口，`contextWindowOptions` 提供可选窗口。示例为 M4 和 DeepSeek Flash 配置了 400K 和 1M，为 M3 系列配置了 512K 和 1M。选择 1M 可能消耗更多额度。M3 支持开关思考，其他三个模型通过 `thinking.effortOptions` 选择强度。示例沿用 MCode 对 M3 系列的单次输出设置（128,000 Token），下表列出插件支持的上限。

## 接入 Claude Code

Claude Code 可沿用验证请求时的环境变量。

```bash
ANTHROPIC_BASE_URL="$CPA_URL" ANTHROPIC_AUTH_TOKEN="$CPA_API_KEY" \
  claude --model MiniMax-M3.1-Flash
```

## 从已有渠道迁移

本 Fork 使用独立的插件 ID `cpa-minimax-oauth`。CPA 按插件 ID 和版本命名安装文件，GitHub 用户名不会加入文件名。Provider 和 OAuth 凭证的 `type` 均为 `minimax`。

**以下插件请与本插件择一启用。**

- 原版 `cpa-minimax-code` 和 [omc-free-tier](https://github.com/leoTang1019/omc-free-tier) 都注册了 `minimax-code` 登录入口。实测 `omc-free-tier` v0.16.0 设置 `disabled_providers: [minimax-code]` 后仍会注册国内站和国际站入口。
- `cpa-minimax` 使用相同的 `minimax` 凭证类型。模型前缀无法区分登录入口或凭证类型。

迁移前备份 CPA 配置、动态库和凭证。停用旧插件后即可保留它供回退。如果准备卸载，将旧动态库移到插件扫描目录之外，注意检查 `plugins/linux/amd64/` 等平台子目录。

- **从本 Fork 的试用版升级**。把配置从 `plugins.configs.minimax-code` 移到 `plugins.configs.cpa-minimax-oauth`，保留原有签到设置，删除旧的 `region` 配置。已登录的账号沿用凭证里的站点。已有的 `minimax` 凭证可直接使用。手动签到脚本请改用下方的新管理地址。
- **从原版 OAuth 插件迁移**。最简单的办法是停用旧凭证，安装后重新登录。要保留现有会话，可在 CPA 停止时把原版 OAuth 凭证 JSON 的 `"type": "minimax-code"` 改为 `"type": "minimax"`，文件名和令牌保持原样。客户端里的 `mm-*` 别名按下表更新。
- **在 OAuth 页面添加过 MiniMax API Key**。[cpa-minimax](https://github.com/dillonzq/cpa-minimax/blob/HEAD/internal/plugin/plugin.go#L23) 通过 CPA 的 OAuth 入口录入 API Key。先停用该插件和对应的 API Key 凭证，再通过本插件完成设备授权。
- **在 CPA 的「API 提供商」中配置过 API Key**。一把密钥可以提供多个模型。若要让同名模型只走 OAuth，请移除旧渠道中重叠的模型映射。其他模型仍要使用这把密钥时，保留该渠道。整条渠道都迁走后再停用它。

如果迁移后缺少模型，请对照 MiniMax Code 的账号目录，并检查 CPA 的 `oauth.excluded-models.minimax` 是否排除了目标模型。

重新启用插件后，用下面的命令检查实际加载的版本。返回的 `version` 应与构建脚本打印的版本一致，`checkin.auto_checkin` 应与配置一致。

```bash
curl -fsS -H "Authorization: Bearer $CPA_MANAGEMENT_KEY" http://127.0.0.1:8317/v0/management/plugins/cpa-minimax-oauth/status
```

## 模型

**MiniMax Code 和订阅 API 的可用模型有差异。** 国内站实测的 MiniMax Code 目录提供 M4、DeepSeek Flash、M3.1 Flash 和 M3。订阅 API 还提供 M2.7 和 M2.7 Highspeed，这两个模型未出现在此次 OAuth 目录中。需要继续使用它们时，可在 CPA 的 API Key 渠道单独保留这两个模型的映射。

CPA 加载凭证时，插件向 MiniMax Code 查询该账号的聊天模型、输入类型和思考强度，过滤已停用及非文本输出模型。目录按会话缓存，过期后由 CPA 下次查询时更新。上游查询失败时使用下表中的内置列表。

插件不添加模型前缀。需要区分多个渠道的同名模型时，请在 CPA 中为凭证设置前缀。

表中列出插件声明的最大 Token 数。客户端的默认窗口可能更小，例如 M4 默认 400K，可选 1M。账号目录可能只包含表中部分模型，也可能出现尚未列入表格的新模型。

| 客户端模型 ID | 原版别名 | 上下文 | 最大输出 |
| --- | --- | ---: | ---: |
| `MiniMax-M4` | — | 1,000,000 | 262,144 |
| `DeepSeek-V4.1-Flash-1217` | — | 1,000,000 | 393,216 |
| `MiniMax-M3.1-Flash` | `mm-m3.1-flash` | 1,000,000 | 512,000 |
| `MiniMax-M3` | `mm-m3` | 1,000,000 | 512,000 |

插件把 `DeepSeek-V4.1-Flash-1217` 映射为 MiniMax Code 使用的 `DeepSeek-Flash`。如果上游返回了其他模型，插件会拒绝响应，并在日志中记录 `upstream switched model`，避免默默使用替代模型。

## 额度与签到

在 CPA 或 Oh My CPA 的凭证页刷新额度，可查看个人套餐和积分。套餐与积分独立查询，缺少其中一项时仍会显示另一项。会员接口提供套餐到期日、免费积分和付费积分时，插件会一并展示。免费积分可能来自多种活动。积分明细按未过期批次汇总，最多读取 100 批。明细不完整时仍可显示会员接口返回的余额，省略依赖完整明细的统计。

**5 小时额度归零后，插件仍会转发请求。** 部分套餐的部分模型还能使用周额度。插件分别展示两个窗口，不根据其中一个窗口停用凭证或隐藏模型。实际可用性由 MiniMax 判断，遇到限流时客户端仍会收到上游错误。

积分项末尾的 `tp_remains` 是 MiniMax 会员接口返回的原始数值，具体含义和单位尚未确认。插件保留零值，缺少该字段时不显示，也不用它判断模型是否可用。

自动签到默认开启，每天北京时间 10:00 执行。在 CPA 插件设置中修改 `checkin-time` 即可调整时间，例如填 `"08:30"`。使用 24 小时制，时间按北京时间计算，与服务器时区无关。关闭 `auto-checkin` 后仍可手动签到，OAuth 凭据由 CPA 独立续期。

到点后，插件为已启用的账号签到，全部完成就等到次日。遇到网络错误等临时故障，20 分钟后重试失败的账号。没有可用账号时也会在 20 分钟后再查一次。

如果启动时已过签到时间，插件会等 20 秒让 CPA 加载凭据，再补签一次。当天的完成记录只保存在内存中，重启后再次提交时，MiniMax 会返回「已签到」。签到只领取积分，不会触发重置卡领取。

| 入口 | 用途 |
| --- | --- |
| `GET /v0/management/plugins/cpa-minimax-oauth/status` | 使用 CPA 管理密钥查看状态 |
| `POST /v0/management/plugins/cpa-minimax-oauth/checkin` | 使用 CPA 管理密钥为全部启用账号签到 |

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

## 使用说明与风险

这是独立维护的第三方插件，与 MiniMax、Anthropic 和 CLIProxyAPI 官方均无隶属关系。插件使用 MiniMax Code 的内部接口，接口变更或限流可能影响可用性。

MIT 许可证覆盖本项目的软件代码。使用 MiniMax 服务时，请遵守 [MiniMax 服务条款](https://www.minimax.io/terms) 和所用套餐的规定。请使用本人账号，留意共享账号、转售额度等行为带来的封号风险。

请妥善保管 OAuth 凭证和管理密钥，勿将凭证文件、令牌或含有这些信息的日志提交到公开仓库。

## 参考与致谢

感谢 [ThomasJLasky/cpa-minimax-code](https://github.com/ThomasJLasky/cpa-minimax-code) 提供设备码登录、模型转发和签到的基础实现。

国内站与国际站的登录入口、模型发现、套餐和积分字段、按凭证限制并发，以及管理接口的路径设计，参考了 Nolan Teh 的 [omc-free-tier v0.16.0](https://github.com/leoTang1019/omc-free-tier/tree/v0.16.0/go)（MIT）。

## License

[MIT](LICENSE) © 2026 [enihsyou](https://github.com/enihsyou)
