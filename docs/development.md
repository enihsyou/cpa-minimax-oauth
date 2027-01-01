# 开发与维护

## 插件定位与请求头透传

MiniMax OAuth 让客户端通过 CPA 使用 MiniMax Code 订阅。以 `POST /v1/messages` 为例，CPA 接收客户端请求、选择凭证并调用插件。插件用独立的 MiniMax Code OAuth 凭证构造上游请求，通过 CPA 的 HTTP 桥接发送到 Mavis 的 `/mavis/api/v1/llm/v1/messages`。

客户端可以使用 Anthropic Messages 格式。判断上游需要哪些字段时，优先参考 MiniMax Code 在相同场景下的请求和 Mavis 的实际响应。MiniMax 开放平台的兼容接口与 Mavis 是不同的入口，前者的接入示例不能单独证明后者依赖某个请求头。

推理和 Token 计数共用 [`newMavisLLMRequest`](../cmd/cpa-minimax-oauth/upstream.go)。插件按白名单继承会话、轮次、阶段、代理和时区信息，不补造缺失的会话或轮次 ID。上游认证、客户端身份和协议版本由插件设置，避免把 CPA 客户端密钥或无关的客户端信息发给上游。`requests.passthrough-headers` 控制 CPA 向客户端回传响应头，不控制这份请求头白名单。

扩展白名单时，请在 PR 中说明以下三点。

1. **用户遇到了什么问题？** 给出客户端、模型、相关配置和复现步骤，说明现有行为与预期的差异。
2. **上游如何使用这个头？** 说明它对应的功能、适用的接口和取值范围。一个头能携带多个功能开关时，说明哪些值需要转发。
3. **怎样验证改动有效？** 在其他条件相同的情况下，对比有无该头时的实际行为。用脱敏样例或[隔离集成测试](#隔离集成测试)检查应转发的值、缺省行为和凭证隔离。只验证请求头已复制，无法说明用户遇到的问题已经解决。

## 本地构建与检查

```bash
go test -race -count=1 ./...
go vet ./...
bash scripts/build.sh --package
```

打包需要 Python 3，产物和校验和位于 `dist/`。模型映射见 [models.go](../cmd/cpa-minimax-oauth/models.go)，套餐查询见 [subscription.go](../cmd/cpa-minimax-oauth/subscription.go)，签到调度见 [checkin.go](../cmd/cpa-minimax-oauth/checkin.go)。[testharness](../cmd/testharness/) 离线检查动态库 C ABI 版本校验、注册、异常路径宿主缓冲区释放和优雅退场，不读取本机凭证。网络请求通过 CPA 的 HTTP 回调执行，联调需要真实 CPA 宿主。

## 更新 README 凭证卡片

在装有 `cwebp` 的 macOS 上，从仓库根目录运行 `python3 scripts/oauth_card.py`，即可更新 [README 预览图](oauth-card.webp)。脚本用 Python 标准库将示例数据和插件图标写入临时 SVG，由系统自带的 `sips` 渲染为 PNG，再用 `cwebp` 输出 2 倍无损 WebP。配图参考 Oh My CPA v0.5.7 的浅色主题，生成时无需浏览器或真实账号。

## 隔离集成测试

准备好 [CLIProxyAPI v8.1.32](https://github.com/router-for-me/CLIProxyAPI/tree/v8.1.32) 的可执行文件后，在 macOS 或 Linux 上运行以下命令。

```bash
python3 scripts/integration.py /path/to/cli-proxy-api
```

测试启动独立的 CPA 进程，在 `dist/` 下临时创建配置、模拟凭证和动态库。Go 构建覆盖文件将测试版插件的 MiniMax 地址指向保留域名，由 CPA 的本地 HTTP 代理模拟上游。测试检查模型目录与回退日志、额度与重置卡展示、周额度耗尽后仍转发请求、CPA 模型级冷却与凭证设置保留、签到日志与额度视图回显、上游 Token 计数（含失败回退 0）、普通和流式推理、首包前 503 重试、并发排队取消、客户端断开、认证过期续期及 400、429 响应。运行约需 20 秒，主要是在等签到定时器。

CI 和 Release 都会从[固定的 CPA 提交](../.github/actions/integration/action.yml)构建宿主并运行这组测试。升级测试基线时同步更新提交和本文的版本号。发布包单独构建，使用真实的 MiniMax 地址。

## 凭证显示

新登录使用站点和账号 ID 的 SHA-256 前 16 个十六进制字符作为账号指纹，再附上登录时的套餐，例如 `minimax-0123456789abcdef-m-plan-build.json`。改昵称不会改变文件名，切换套餐后重新登录会保留指纹并更新后缀。查询不到账号 ID 时使用随机值。短指纹会让同一账号的记录可以相互关联，请勿把它当作匿名化保证。

Oh My CPA 的凭证标题优先读取 CPA 的 `email`，其次是 `project_id` 和文件名。插件通过运行时属性 `account_email` 提供 MiniMax 昵称，CPA 管理接口的 `email` 因此可能是昵称。凭证使用 `label` 保存昵称，不额外存储邮箱。

## 额度查询与签到调度

默认只查询套餐和重置卡。开启 `show-credits` 后并行查询套餐与积分，摘要展示会员接口返回的正数分类余额。`show-credit-bar` 控制积分条和到期提示，`show-credit-details` 控制消耗和累计发放，以及积分条下的分类余额。Oh My CPA 的原始配额诊断复用同一份摘要。免费积分可能来自多种活动。余额、消耗和累计发放只统计未过期批次。最多读取 100 批。明细不完整时仍可显示会员接口返回的余额，省略依赖完整明细的统计。

到点后，插件为已启用的账号签到，全部完成就等到次日。失败后每隔 20 分钟重试一次，最多重试 3 次，已完成的账号会跳过。读取账号列表失败也占一次尝试。日志中的 `attempt=4/4 retries exhausted` 表示当天停止重试，用户仍可在手机上签到。没有可用账号时也会在 20 分钟后再查一次。

如果启动时已过签到时间，插件会等 20 秒让 CPA 加载凭据，再补签一次。当天的完成记录只保存在内存中，重启后再次提交时，MiniMax 会返回「已签到」。日志中的 `minimax checkin` 按本轮统计新领取账号、已领账号、失败账号和新增积分。只有领取结果 1（成功）和 2（已领）算完成。签到只领取积分，不会触发重置卡领取。

## 发布新版本

[Release 工作流](../.github/workflows/release.yml) 从 Git 标签读取版本，自动写入插件和 ZIP 文件名。无需手改 Go 源码。本地构建默认使用 `0.0.0-dev`，可用 `VERSION=0.7.0 bash scripts/build.sh --package` 指定版本。

- **试打包**：工作流合入默认分支后，进入 GitHub 的 Actions → Release → Run workflow，选中待测分支。手动运行只生成 `release-assets` 构建产物，不打标签、不发布。
- **预发布**：推送形如 `v0.7.0-rc.1` 的标签，生成 GitHub Pre-release。也支持 `alpha.N` 和 `beta.N`。预发布版不会被标为 Latest。
- **正式发布**：在准备发布的提交上创建并推送 `vX.Y.Z` 标签。下面以 `v0.7.0` 为例。

```bash
git tag -a v0.7.0 -m "MiniMax OAuth v0.7.0"
git push origin refs/tags/v0.7.0
```

工作流先校验同一提交上的 CI 检查状态（已通过则直接复用，运行中则等待，尚未运行才自动补跑），再构建六个平台的动态库，逐包检查文件名、内容、系统和架构。全部通过后才创建 Release，附带从 `CHANGELOG.md` 提取的更新说明、六个 ZIP 和一份 `checksums.txt`。发布使用 GitHub 自带的 `GITHUB_TOKEN`，仅发布任务需要仓库内容写权限。

## Token 计数

CPA 将客户端的 `/v1/messages/count_tokens` 请求交给插件。插件按 MiniMax Code CLI 的请求体约定剔除生成参数并将字符串形式的 `system` 归一化为文本块数组后，直接通过宿主 HTTP 桥接转发到上游 `/messages/count_tokens`（超时 3 秒）。上游不可用、返回非 200 或响应异常时直接返回 `{"input_tokens": 0}`，不做本地分词回退，也不触发凭证冷却。实际计费和用量统计仍以 MiniMax 返回的 `usage` 为准。

## 客户端版本与指纹风险

[upstream.go](../cmd/cpa-minimax-oauth/upstream.go) 中定义了签到查询参数 `desktop_version`（`mcodeVer`，随 MiniMax Code 版本维护）、推理请求的 `User-Agent`（`desktopUA`）和默认 `X-Mavis-Agent-Id`。

需要注意两类潜在变化：

- **客户端版本校验**：若 MiniMax 上调 `desktop_version` 下限或开始校验推理端版本号，固定常量会触发上游拒绝，必须更新并重新发布插件。
- **非 MCode 客户端风控**：通过 CPA 接入的其他客户端通常不携带 `X-Mavis-*` 会话头，若上游后续加强客户端指纹校验，这类流量可能更早遇到限流或拦截。

这些字段暂不提供配置项。若上游拒绝请求，先核实失败原因，再按[请求头透传原则](#插件定位与请求头透传)评估是否需要调整。
