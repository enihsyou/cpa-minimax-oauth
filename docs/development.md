# 开发与维护

```bash
go test -race -count=1 ./...
go vet ./...
bash scripts/build.sh --package
```

打包需要 Python 3，产物和校验和位于 `dist/`。模型映射见 [models.go](../models.go)，套餐查询见 [subscription.go](../subscription.go)，签到调度见 [checkin.go](../checkin.go)。[testharness](../testharness/) 是独立调试工具，部分命令会读取本机 MCode 凭证，请使用隔离的测试账号。

## 管理接口

使用 [CPA Management API v8](https://help.router-for.me/cn/management/apiv8.html)。先设置管理密钥 `CPA_MANAGEMENT_KEY`，再用下列命令查询状态。示例依赖 `curl` 和 `jq`。

```bash
base="${CPA_URL:-http://127.0.0.1:8317}/v8/management"
id=cpa-minimax-oauth
auth="Authorization: Bearer ${CPA_MANAGEMENT_KEY:?请设置管理密钥}"
generation=$(curl -fsS -H "$auth" "$base/plugins" |
  jq -er --arg id "$id" '.plugins[] | select(.id == $id and .effective_enabled) | .runtime_generation') || exit 1
route="$base/plugin-routes/$id/plugins/$id"
curl -fsS -H "$auth" -H "X-CPA-Plugin-Generation: $generation" "$route/status"
```

v8 用第一个 `$id` 选择插件。后面的 `/plugins/$id/status` 是本插件声明的完整路径，前缀由插件自行选择。CPA v8.1.31 注册时仍按 HTTP 方法和路径全局去重，冲突时跳过低优先级路由，因此这里用插件 ID 区分不同插件的 `/status` 和 `/checkin`。只有请求头中的 `runtime_generation` 需要在重载或升级后重新查询。

要立即为全部启用账号签到，在同一终端执行以下命令。

```bash
curl -fsS -X POST -H "$auth" -H "X-CPA-Plugin-Generation: $generation" "$route/checkin"
```

## 凭证显示

新登录使用站点和账号 ID 的 SHA-256 前 16 个十六进制字符作为账号指纹，再附上登录时的套餐，例如 `minimax-0123456789abcdef-m-plan-build.json`。改昵称不会改变文件名，切换套餐后重新登录会保留指纹并更新后缀。查询不到账号 ID 时使用随机值。短指纹会让同一账号的记录可以相互关联，请勿把它当作匿名化保证。

Oh My CPA 的凭证标题优先读取 CPA 的 `email`，其次是 `project_id` 和文件名。插件通过运行时属性 `account_email` 提供 MiniMax 昵称，CPA 管理接口的 `email` 因此可能是昵称。凭证使用 `label` 保存昵称，不额外存储邮箱。

## 额度查询与签到调度

套餐与积分独立查询，缺少其中一项时仍会显示另一项。开启 `show-credit-details` 后，摘要会附加免费和付费积分、消耗、累计发放和批次。Oh My CPA 的原始配额诊断复用同一份摘要。免费积分可能来自多种活动。积分明细按未过期批次汇总，最多读取 100 批。明细不完整时仍可显示会员接口返回的余额，省略依赖完整明细的统计。

到点后，插件为已启用的账号签到，全部完成就等到次日。遇到网络错误等临时故障，20 分钟后重试失败的账号。没有可用账号时也会在 20 分钟后再查一次。

如果启动时已过签到时间，插件会等 20 秒让 CPA 加载凭据，再补签一次。当天的完成记录只保存在内存中，重启后再次提交时，MiniMax 会返回「已签到」。签到只领取积分，不会触发重置卡领取。

## 发布新版本

[Release 工作流](../.github/workflows/release.yml) 从 Git 标签读取版本，自动写入插件和 ZIP 文件名。无需手改 Go 源码。本地构建默认使用 `0.0.0-dev`，可用 `VERSION=0.7.0 bash scripts/build.sh --package` 指定版本。

- **试打包**：工作流合入默认分支后，进入 GitHub 的 Actions → Release → Run workflow，选中待测分支。手动运行只生成 `release-assets` 构建产物，不打标签、不发布。
- **预发布**：推送形如 `v0.7.0-rc.1` 的标签，生成 GitHub Pre-release。也支持 `alpha.N` 和 `beta.N`。预发布版不会被标为 Latest。
- **正式发布**：在准备发布的提交上创建并推送 `vX.Y.Z` 标签。下面以 `v0.7.0` 为例。

```bash
git tag -a v0.7.0 -m "MiniMax OAuth v0.7.0"
git push origin refs/tags/v0.7.0
```

工作流先运行静态检查和竞态测试，再构建五个平台的动态库，逐包检查文件名、内容、系统和架构。全部通过后才创建 Release，附带自动生成的更新说明、五个 ZIP 和一份 `checksums.txt`。发布使用 GitHub 自带的 `GITHUB_TOKEN`，仅发布任务需要仓库内容写权限。
