# 更新日志

本文件记录 `cpa-minimax-oauth` 自 [ThomasJLasky/cpa-minimax-code v0.6.1](https://github.com/ThomasJLasky/cpa-minimax-code/releases/tag/v0.6.1)（`b50bf092`）分叉独立维护以来的主要变更。

## 未发布

### 升级提示

要跟随 CPA 的冷却策略，请移除旧认证文件中的 `disable_cooling` 字段。

### 与 MiniMax Code 0.9.1 对齐

- 国内站和国际站的模型推理、模型目录、账号查询和签到分别改用 `code.minimax.cn` 和 `code.minimax.io`，跟随 0.8.9 起的默认地址。OAuth 登录、刷新和开放平台额度查询的域名保持不变。
- 签到前从账号接口获取 `realUserID`，保留大小写，按包含 `/minimax-cloud/api/v1` 的完整路径和查询串计算签名。获取身份失败时跳过本次领取，按原计划重试。
- 签到请求的 `desktop_version` 更新为 `0.9.1`，`device_platform` 保持 `web`。账号、积分和套餐额度查询改用 `device_platform=mcode`。
- 签到和账号查询按运行平台填写 `os_name`，并使用 `client=mcode` 和 `browser_name=mcode`。
- 模型目录请求不再显式设置 `User-Agent` 和 `X-Mavis-Agent-Id`。

### 变更

- 推理和 Token 计数请求保留下游传入的 Mavis 会话 ID、轮次 ID、轮次阶段、代理 ID 和时区偏移。缺少会话或轮次 ID 时不自行生成。
- 开启 CPA 的 `requests.passthrough-headers` 后，成功响应可透传 `X-Session-Id`、`X-Mavis-Session-Id` 等上游业务头，保留多值字段。插件过滤常见凭证字段，逐跳字段和下游传输由 CPA 处理。
- 旧版开启 `cooldown-on-weekly-limit` 后，插件会在确认周额度用尽时拦截请求，连免费积分也无法使用。新版移除了这个开关，继续转发请求，由 MiniMax 按模型规则使用免费积分。是否允许使用付费积分，请在 MiniMax 管理后台设置。
- 认证文件的模型列表中，类型标签（`type`）从 `chat` 改为 `minimax`，模型 ID 和调用方式保持不变。
- 自动签到默认时间从北京时间 `10:00` 调整为 `00:00`，已配置的 `checkin-time` 保持不变。

## [0.7.1] - 2026-12-21

### 新增

- 支持在额度视图展示账号可用重置卡，并通过 CPA `quota.reset` 手动触发单次核销（不自动触发、不额外重试）。
- 额度视图新增当日自动签到状态与领取积分的单行摘要指标。
- 推理请求在首包输出前遇到上游瞬态 `502`、`503` 或 `429` 错误时自动单次重试。
- `/v1/messages/count_tokens` 改为直接通过 CPA 宿主 HTTP 桥接透传至上游端点，上游不可用或失败时直接返回 `0`，不再依赖本地分词估算。

### 调整与优化

- 登录入口显示名统一补充 `OAuth` 后缀，国际站入口更名为 `MiniMax Code 国际版 OAuth`。
- 额度摘要默认隐藏 `tp_remains`，仅在开启 `show-credit-details` 时按原名展示。
- 模型目录拉取失败回退至内置列表时，输出脱敏警告日志。
- 整理仓库布局，将 Go 入口移至 `cmd/`、配置示例移至 `docs/examples/`；CI 增加仓库隐私审计，并扩展 CPA 隔离集成测试以覆盖上游 `count_tokens`、重置卡、首包前重试、并发控制和签到额度回显。
- 同步更新文档，补充 CPA v8 插件热加载操作指南，以及 README 免责声明和官方 `MiniMax-AI/minimax-code` 参考致谢。

## [0.7.0] - 2026-12-21

基于 [ThomasJLasky/cpa-minimax-code v0.6.1](https://github.com/ThomasJLasky/cpa-minimax-code/releases/tag/v0.6.1) 建立独立的 `cpa-minimax-oauth` 仓库并发布首个分叉版本。

### 插件标识与 OAuth 登录

- 使用独立插件 ID `cpa-minimax-oauth` 与运行时显示名 `MiniMax OAuth`，路由和凭证类型统一为 `minimax`。
- 拆分国内站（`minimax-code`）与国际站（`minimax-code-global`）设备码登录入口，重载时按凭证区域恢复对应站点；设备登录轮询遇到临时网络故障时保持会话不中断。
- 新凭证文件名改为站点与账号短指纹加登录时套餐档位，管理界面显示 MiniMax 昵称；内嵌 MiniMax 图标，并为插件商店提供简体中文、英文与繁体中文描述和标签。

### 模型发现与推理转发

- 按账号实时拉取 MiniMax Code 官方模型目录（支持 M4、DeepSeek Flash 等）与推理档位，沿用官方模型 ID，不再硬编码覆盖。
- 全部上游流量改走 CPA 宿主 HTTP 桥接，保留代理、请求取消、热卸载流式排空及上游状态码与重试信息。
- 流式响应在发出 `message_start` 前校验模型以拦截静默回落，拒绝日志与客户端错误收紧为结构化脱敏诊断。
- 支持按凭证设置最大并发数（`max-concurrency`，默认 `0` 表示插件不限并发）。

### 套餐额度、冷却与自动签到

- 额度视图展示 M Plan / Token Plan 档位、到期日、5 小时与周额度、免费/付费积分余额及 7 天内过期提醒，支持通过 `show-credit-details` 按需展开积分明细。
- 支持可选在周额度耗尽后按请求模型触发 CPA 原生冷却（默认关闭）。
- 自动签到默认开启，按可配置的北京时间每日执行（默认 `10:00`），失败后间隔 20 分钟最多重试 3 次，结果输出到 CPA 日志；移除内置控制台、匿名静态资源及自定义管理接口。

### 工程与发布

- 新增六平台（`darwin`/`linux`/`windows` × `amd64`/`arm64`）自动构建与打包发布工作流、插件契约验证、仓库隐私审计脚本及隔离 CPA 集成测试。
- 精简 README 快速上手流程，拆分安装、客户端接入、额度规则、迁移冲突与开发发布文档。

[0.7.1]: https://github.com/enihsyou/cpa-minimax-oauth/compare/v0.7.0...v0.7.1
[0.7.0]: https://github.com/enihsyou/cpa-minimax-oauth/compare/b50bf092e70b96b58fd6d96db951a7be36f07225...v0.7.0
