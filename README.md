# MiniMax OAuth for CLIProxyAPI

<img src="docs/oauth-card.webp" width="576" alt="Oh My CPA 中的 MiniMax 凭证卡片">

让 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)（CPA）通过独立的 MiniMax Code OAuth 会话调用 M4、DeepSeek Flash 等模型。客户端只需连接 CPA，由网关统一管理凭证、续期和用量统计。

从 [ThomasJLasky/cpa-minimax-code v0.6.1](https://github.com/ThomasJLasky/cpa-minimax-code/tree/b50bf092e70b96b58fd6d96db951a7be36f07225) 分叉单独维护；之前在使用 [cpa-minimax-code](https://github.com/ThomasJLasky/cpa-minimax-code)、[omc-free-tier](https://github.com/leoTang1019/omc-free-tier) 或 [cpa-minimax](https://github.com/dillonzq/cpa-minimax)？请先看[迁移与冲突说明](docs/migration.md)，避免重复注册登录入口或凭证类型。

## 主要功能

- **独立设备码 OAuth 登录**：分别支持国内站和国际站，与本机 MCode 会话隔离，自动续期并在网络抖动时重试。
- **动态模型发现与转发**：按账号实时拉取 MiniMax Code 官方模型目录（支持 M4、DeepSeek Flash、M3.1 Flash 等），沿用官方模型 ID；支持 Anthropic Messages 流式/非流式转发、首包前瞬态错误单次重试、防上游静默切换模型拦截，以及上游 Token 计数透传。
- **套餐额度与积分视图**：在 CPA 或 Oh My CPA 展示 M Plan / Token Plan 档位、到期日、5 小时与周额度、可用重置卡张数与最早到期时间、当日自动签到状态，支持按需显示积分余额和明细。
- **并发控制与每日签到**：支持为每份凭证设置并发上限，按北京时间每日自动签到。
- **平台集成**：全部上游流量走 CPA 宿主 HTTP 桥接，保留代理、取消和流式错误处理；不暴露自定义管理接口，提供六平台动态库。

本地开发、测试与构建请看[开发与发布指南](docs/development.md)。

## 快速上手

### 安装插件

在 CPA 的 `plugins.store-sources` 中追加本仓库的插件源，保留已有的其他来源。也可以[手动安装 Release](docs/installation.md#从-release-手动安装)或[从源码构建](docs/installation.md#从源码构建)。

```yaml
plugins:
  enabled: true
  store-sources:
    - "https://raw.githubusercontent.com/enihsyou/cpa-minimax-oauth/main/registry.json"
```

刷新插件商店，搜索 **MiniMax OAuth**，确认来源为 `enihsyou/cpa-minimax-oauth`，安装并启用 `cpa-minimax-oauth`。

### 登录 MiniMax

在 CPA 管理面板打开 **OAuth 登录**，国内站选 **MiniMax Code OAuth**（`minimax-code`），国际站选 **MiniMax Code 国际版 OAuth**（`minimax-code-global`）。按提示打开验证页面并完成设备授权。授权完成后，在凭证列表中确认 `minimax` 账号处于启用状态。

网关可以独立登录，无需在服务器上安装 MiniMax Code。请勿从电脑复制 MCode 的令牌给网关共用，刷新令牌轮换时，另一个客户端可能失去登录态。

### 接入客户端

- [MiniMax Code 与 T3 Code](docs/clients.md#让-minimax-code-通过-cpa-调用模型) 可直接参考 [MCode 配置示例](docs/examples/mcode-config.yaml)。
- [Claude Code](docs/clients.md#接入-claude-code) 可通过环境变量指定 CPA 地址和客户端密钥。

MiniMax Code 接入 CPA 时仅推理请求经过网关。如需使用其内置的 Web Search（`web_search`），仍需在 MiniMax Code 中独立完成 OAuth 登录（例如运行 `/login`），切勿与 CPA 共用凭证文件；不登录时也可改接外部搜索 MCP，详见[客户端说明](docs/clients.md#让-minimax-code-通过-cpa-调用模型)。

插件按账号发现模型，使用与订阅 API 一致的模型 ID，不添加前缀。OAuth 和订阅 API 的可用模型有差异，详见[模型与上下文限制](docs/clients.md#模型)。

## 为什么用 OAuth

同一个 M Plan 账号，通过订阅 API Key 调用时，MiniMax 网页上的来源是「订阅 API 调用」。用这个插件转发的 DeepSeek Flash 和 M4 请求，实测记在「MiniMax Code」名下，同时也能在 CPA 查到。

来源会影响部分模型的[错峰优惠](https://platform.minimax.cn/docs/m-plan/off-peak-offer)。插件负责登录和转发，具体使用套餐额度还是积分、享受什么折扣，由 MiniMax 按账号、模型和时段结算。

仅使用免费积分的账号也能登录。想在多个平台之间切换免费模型，可以看看 [OMC Free Tier](https://github.com/leoTang1019/omc-free-tier)。

## 额度与签到

在 CPA 或 Oh My CPA 的凭证页刷新额度，可查看套餐、5 小时和周额度。开启 `show-credits` 后还可查看免费和付费积分余额。套餐用尽后是否使用积分，请在 MiniMax 账号后台设置。各模型的窗口规则和积分明细见[套餐额度与积分](docs/quota.md)。

自动签到默认开启，每天北京时间 00:00 执行。在 CPA 插件设置中修改 `checkin-time` 即可调整时间，例如填 `"08:30"`。使用 24 小时制，时间按北京时间计算，与服务器时区无关。在 CPA 日志中搜索 `minimax checkin` 可查看签到结果。关闭 `auto-checkin` 不会影响 OAuth 凭据续期。

## 使用说明与风险

这是独立维护的第三方插件，与 MiniMax、Anthropic 和 CLIProxyAPI 官方均无隶属关系。插件使用 MiniMax Code 的内部接口，接口变更或限流可能影响可用性。

MIT 许可证覆盖本项目的软件代码。使用 MiniMax 服务时，请遵守 [MiniMax 服务条款](https://www.minimax.io/terms) 和所用套餐的规定。请使用本人账号，留意共享账号、转售额度等行为带来的封号风险；使用本插件产生的一切后果（包括但不限于限流或封号）均由使用者自行承担，本项目不承担任何责任。

新凭证文件名包含短指纹和登录时查到的套餐档位，管理界面仍会显示昵称。分享日志或截图时请遮盖个人信息。请妥善保管 OAuth 凭证和管理密钥，勿将凭证文件、令牌或含有这些信息的日志提交到公开仓库。

## 参考与致谢

感谢 [ThomasJLasky/cpa-minimax-code](https://github.com/ThomasJLasky/cpa-minimax-code) 提供设备码登录、模型转发和签到的基础实现。

国内站与国际站的登录入口、模型发现、套餐和积分字段、按凭证限制并发，参考了 Nolan Teh 的 [omc-free-tier v0.16.0](https://github.com/leoTang1019/omc-free-tier/tree/v0.16.0/go)（MIT）。

部分代码与接口约定（如上游 Token 计数请求格式、重置卡查询及客户端协议细节）参考了官方 [MiniMax-AI/minimax-code](https://github.com/MiniMax-AI/minimax-code)（MCode）。

插件图标取自 [MiniMax 开放平台](https://platform.minimax.cn/favicon.ico)，品牌标识归 MiniMax 所有。

## License

[MIT](LICENSE) © 2026 [enihsyou](https://github.com/enihsyou)
