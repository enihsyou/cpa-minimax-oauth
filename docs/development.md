# 开发与维护

```bash
go test -race -count=1 ./...
go vet ./...
bash scripts/build.sh --package
```

打包需要 Python 3，产物和校验和位于 `dist/`。模型映射见 [models.go](../models.go)，套餐查询见 [subscription.go](../subscription.go)，签到调度见 [checkin.go](../checkin.go)。[testharness](../testharness/) 是独立调试工具，部分命令会读取本机 MCode 凭证，请使用隔离的测试账号。

## 管理接口

| 入口 | 用途 |
| --- | --- |
| `GET /v0/management/plugins/cpa-minimax-oauth/status` | 使用 CPA 管理密钥查看状态 |
| `POST /v0/management/plugins/cpa-minimax-oauth/checkin` | 使用 CPA 管理密钥为全部启用账号签到 |

## 额度查询与签到调度

套餐与积分独立查询，缺少其中一项时仍会显示另一项。会员接口提供套餐到期日、免费积分和付费积分时，插件会一并展示。免费积分可能来自多种活动。积分明细按未过期批次汇总，最多读取 100 批。明细不完整时仍可显示会员接口返回的余额，省略依赖完整明细的统计。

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
