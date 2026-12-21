# MiniMax OAuth 开发约定

本项目基于 ThomasJLasky/cpa-minimax-code v0.6.1 独立建仓维护，首个计划发布的版本为 v0.7.0。保留原作者的 MIT 版权声明、根提交溯源和 README 致谢。主要服务于希望通过 CLIProxyAPI（CPA）统一统计调用、使用 MiniMax Code 订阅额度的用户。

## 继续工作前

先看 `git status -sb` 和最近的提交。默认分支为 `main`，基线根提交为上游 v0.6.1 快照。后续以实际分支、远端和 CPA v8 返回的运行时版本为准。

[registry.json](registry.json) 的商店文案默认使用简体中文，英文和繁体中文分别放在 `locales.en` 和 `locales.zh-Hant`。更新描述和标签时同步三个版本，品牌名统一为 `MiniMax OAuth`。Oh My CPA 会为缺少翻译的字段使用默认值。商店翻译不影响插件配置项。

- 插件 ID 为 `cpa-minimax-oauth`，运行时显示名为 `MiniMax OAuth`。改名时同时检查 [dispatch.go](cmd/cpa-minimax-oauth/dispatch.go)、商店目录和注册测试。
- CPA v8.1.32 的运行时 Metadata 没有 Description 字段。Oh My CPA 从商店目录或安装记录读取描述，手动安装可能留空。无需向 CPA 配置添加描述字段。

## 容易影响用户的改动

- 登录入口是 `minimax-code` 和 `minimax-code-global`，路由和凭证类型用 `minimax`。网关独立完成设备授权，避免与本机 MCode 共用刷新令牌。凭证类型和文件路径会影响历史统计关联，改显示昵称时保留文件名。详见[迁移说明](docs/migration.md)。
- 优先采用账号返回的 MiniMax Code 模型目录。订阅 API 的模型范围可能更广。模型 ID 沿用官方名称，前缀交给 CPA 配置。
- 套餐和积分仅用于展示，扣费由 MiniMax 根据账号设置处理。按上游错误分类交给 CPA 调度，保留凭证显式设置的 `disable_cooling`。仅在开启 `show-credit-details` 时按原名 `tp_remains` 展示，不用于调度。详见[额度说明](docs/quota.md)。
- `max-concurrency` 默认 0，表示插件不限并发。自动签到默认北京时间 00:00，失败后每隔 20 分钟最多重试 3 次，结果见 CPA 日志与额度视图。支持展示可用重置卡并通过 CPA `quota.reset` 手动单次核销（不自动触发、不额外重试）。已移除自定义管理接口和手动签到入口。
- 上游流量走 CPA 宿主 HTTP 桥接，保留代理、取消和流式错误处理。管理操作使用 CPA v8。不要把真实凭证、账号标识、内网地址或生产数据写进测试、日志示例和提交。
- 部署更新到运行中的 CPA v8 时优先热加载而非重启宿主：将新动态库以带版本号的新文件名（`<插件ID>-v<版本>.<扩展名>`）放入目标平台目录并移走旧文件，再修改 `config.yaml` 触发配置监听器完成热替换；直接覆盖同名文件或只放文件不改配置不会触发重载。

## 验证与发布

Go 1.26+，构建动态库需要 CGO 和 C 编译器。按改动范围运行以下检查。

```sh
go test -race -count=1 ./...
go vet ./...
bash scripts/build.sh --package
python3 scripts/integration.py dist/cli-proxy-api
```

集成测试需要先准备 CPA 可执行文件。以 [CI 固定的宿主版本](.github/actions/integration/action.yml) 为准，使用隔离配置、临时凭证和模拟上游。改动注册、额度、推理或认证时运行这项测试。构建和发布细节见[开发指南](docs/development.md)。

README 保持快速上手，安装、客户端、迁移和额度细节放入对应的 docs 文档。按功能拆分本地提交，使用 `git ai-commit`。推送、打标签、发布和部署均等用户明确要求。
