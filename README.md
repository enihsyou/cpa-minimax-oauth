# MiniMax OAuth for CLIProxyAPI

让 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)（CPA）用独立的 MiniMax Code 会话调用 M4、DeepSeek Flash 等模型。客户端只需连接网关，CPA 负责统计请求、保存凭证和自动续期。你可以在 CPA 或 Oh My CPA 里查看 M Plan / Token Plan 的 5 小时额度、周额度和签到积分。

本项目从 [ThomasJLasky/cpa-minimax-code v0.6.1](https://github.com/ThomasJLasky/cpa-minimax-code/tree/b50bf092e70b96b58fd6d96db951a7be36f07225) 分叉，面向 MiniMax 订阅用户独立维护和发布。从 `v0.7.0` 起使用独立的插件 ID `cpa-minimax-oauth`。详见[与原版的区别](docs/migration.md#与原版的区别)。

已有 [cpa-minimax-code](https://github.com/ThomasJLasky/cpa-minimax-code)、[omc-free-tier](https://github.com/leoTang1019/omc-free-tier) 或 [cpa-minimax](https://github.com/dillonzq/cpa-minimax)？请先看[迁移与冲突说明](docs/migration.md)，避免重复注册登录入口或凭证类型。

[开发与发布指南](docs/development.md)

## 快速上手

### 安装插件

商店安装需要主分支包含本 Fork 的 [registry.json](registry.json) 且已有正式版。若尚未发布，请[从源码构建](docs/installation.md#从源码构建)。也可以[手动安装 Release](docs/installation.md#从-release-手动安装)。

在 CPA 的 `plugins.store-sources` 中追加本仓库的插件源，保留已有的其他来源。

```yaml
plugins:
  enabled: true
  store-sources:
    - "https://raw.githubusercontent.com/enihsyou/cpa-minimax-oauth/main/registry.json"
```

刷新插件商店，搜索 **MiniMax OAuth**，确认来源为 `enihsyou/cpa-minimax-oauth`，安装并启用 `cpa-minimax-oauth`。

### 登录 MiniMax

在 CPA 管理面板打开 **OAuth 登录**，国内站选 **MiniMax Code**（`minimax-code`），国际站选 **MiniMax Code Global**（`minimax-code-global`）。按提示打开验证页面并完成设备授权。授权完成后，在凭证列表中确认 `minimax` 账号处于启用状态。

网关可以独立登录，无需在服务器上安装 MiniMax Code。请勿从电脑复制 MCode 的令牌给网关共用，刷新令牌轮换时，另一个客户端可能失去登录态。

### 验证请求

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

### 接入客户端

- [MiniMax Code 与 T3 Code](docs/clients.md#让-minimax-code-通过-cpa-调用模型) 可直接参考 [MCode 配置示例](examples/mcode-config.yaml)。
- [Claude Code](docs/clients.md#接入-claude-code) 可沿用上面的 CPA 地址和客户端密钥。

插件按账号发现模型，使用与订阅 API 一致的模型 ID，不添加前缀。OAuth 和订阅 API 的可用模型有差异，详见[模型与上下文限制](docs/clients.md#模型)。

## 为什么用 OAuth

同一个 M Plan 账号，通过订阅 API Key 调用时，MiniMax 网页上的来源是「订阅 API 调用」。用这个插件转发的 DeepSeek Flash 和 M3.1 Flash 请求，实测记在「MiniMax Code」名下，同时也能在 CPA 查到。

来源会影响部分模型的[错峰优惠](https://platform.minimax.cn/docs/m-plan/off-peak-offer)。插件负责登录和转发，具体使用套餐额度还是积分、享受什么折扣，由 MiniMax 按账号、模型和时段结算。

仅使用免费积分的账号也能登录。想在多个平台之间切换免费模型，可以看看 [OMC Free Tier](https://github.com/leoTang1019/omc-free-tier)。

## 额度与签到

在 CPA 或 Oh My CPA 的凭证页刷新额度，可查看套餐、5 小时和周额度、积分余额和 7 天内过期的积分。各模型的窗口规则、积分明细和可选的周额度冷却见[套餐额度与积分](docs/quota.md)。

自动签到默认开启，每天北京时间 10:00 执行。在 CPA 插件设置中修改 `checkin-time` 即可调整时间，例如填 `"08:30"`。使用 24 小时制，时间按北京时间计算，与服务器时区无关。在 CPA 日志中搜索 `minimax checkin` 可查看签到结果。关闭 `auto-checkin` 不会影响 OAuth 凭据续期。

## 使用说明与风险

这是独立维护的第三方插件，与 MiniMax、Anthropic 和 CLIProxyAPI 官方均无隶属关系。插件使用 MiniMax Code 的内部接口，接口变更或限流可能影响可用性。

MIT 许可证覆盖本项目的软件代码。使用 MiniMax 服务时，请遵守 [MiniMax 服务条款](https://www.minimax.io/terms) 和所用套餐的规定。请使用本人账号，留意共享账号、转售额度等行为带来的封号风险。

新凭证文件名包含短指纹和登录时查到的套餐档位，管理界面仍会显示昵称。分享日志或截图时请遮盖个人信息。请妥善保管 OAuth 凭证和管理密钥，勿将凭证文件、令牌或含有这些信息的日志提交到公开仓库。

## 参考与致谢

感谢 [ThomasJLasky/cpa-minimax-code](https://github.com/ThomasJLasky/cpa-minimax-code) 提供设备码登录、模型转发和签到的基础实现。

国内站与国际站的登录入口、模型发现、套餐和积分字段、按凭证限制并发，参考了 Nolan Teh 的 [omc-free-tier v0.16.0](https://github.com/leoTang1019/omc-free-tier/tree/v0.16.0/go)（MIT）。

插件图标取自 [MiniMax 开放平台](https://platform.minimax.cn/favicon.ico)，品牌标识归 MiniMax 所有。

## License

[MIT](LICENSE) © 2026 [ThomasJLasky](https://github.com/ThomasJLasky) 和 [enihsyou](https://github.com/enihsyou)
