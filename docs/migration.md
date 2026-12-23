# 从已有渠道迁移

本插件使用独立的插件 ID `cpa-minimax-oauth`。CPA 按插件 ID 和版本命名安装文件，GitHub 用户名不会加入文件名。Provider 和 OAuth 凭证的 `type` 均为 `minimax`。

**以下插件请与本插件择一启用。**

- 原版 [cpa-minimax-code](https://github.com/ThomasJLasky/cpa-minimax-code) 和 [omc-free-tier](https://github.com/leoTang1019/omc-free-tier) 都注册了 `minimax-code` 登录入口。实测 `omc-free-tier` v0.16.0 设置 `disabled_providers: [minimax-code]` 后仍会注册国内站和国际站入口。
- [cpa-minimax](https://github.com/dillonzq/cpa-minimax) 使用相同的 `minimax` 凭证类型。模型前缀无法区分登录入口或凭证类型。

迁移前备份 CPA 配置、动态库和凭证。停用旧插件后即可保留它供回退。如果准备卸载，将旧动态库移到插件扫描目录之外，注意检查 `plugins/linux/amd64/` 等平台子目录。

- **从早期开发版升级**。把配置从 `plugins.configs.minimax-code` 移到 `plugins.configs.cpa-minimax-oauth`，保留原有签到设置，删除旧的 `region` 配置。已登录的账号沿用凭证里的站点。已有的 `minimax` 凭证可直接使用。插件不再注册手动签到接口，请停用调用它的脚本。
- **从原版 OAuth 插件迁移**。最简单的办法是停用旧凭证，安装后重新登录。要保留现有会话，可在 CPA 停止时把原版 OAuth 凭证 JSON 的 `"type": "minimax-code"` 改为 `"type": "minimax"`，文件名和令牌保持原样。客户端里的 `mm-*` 别名（如 `mm-m3.1-flash`、`mm-m3`）按[模型表](clients.md#模型)更新为官方模型 ID。
- **在 OAuth 页面添加过 MiniMax API Key**。[cpa-minimax](https://github.com/dillonzq/cpa-minimax/blob/HEAD/internal/plugin/plugin.go#L23) 通过 CPA 的 OAuth 入口录入 API Key。先停用该插件和对应的 API Key 凭证，再通过本插件完成设备授权。
- **在 CPA 的「API 提供商」中配置过 API Key**。一把密钥可以提供多个模型。若要让同名模型只走 OAuth，请移除旧渠道中重叠的模型映射。其他模型仍要使用这把密钥时，保留该渠道。整条渠道都迁走后再停用它。

如果迁移后缺少模型，请对照 MiniMax Code 的账号目录，并检查 CPA 的 `oauth.excluded-models.minimax` 是否排除了目标模型。

**想保留历史请求关联，请保留凭证类型和 CPA 进程看到的绝对路径。** [CPA v8.1.32](https://github.com/router-for-me/CLIProxyAPI/blob/v8.1.32/sdk/cliproxy/auth/types.go#L702-L754) 默认用这两项生成文件凭证的 `auth_index`。Oh My CPA 可以通过插件提供的昵称显示账号，改昵称不会改变索引。

如果同一账号的凭证已经改名，恢复原路径和原类型后，新请求会重新使用原索引。改名期间记在其他索引下的请求仍保留在各自的索引下。请勿复用其他账号的旧路径，以免混淆统计。

重新启用插件后，在 CPA 插件设置中核对加载的版本和签到设置。

新版只为新登录的账号生成形如 `minimax-0123456789abcdef-m-plan-build.json` 的文件名。后缀取自登录时的套餐，未查到套餐时只保留短指纹。换套餐后重新登录可能生成另一份文件，请检查旧凭证是否仍在启用。旧凭证继续使用原文件名，刷新令牌不会改名。如果旧路径包含个人信息，可以在 CPA 停止后重命名凭证文件。改名会改变 CPA 识别凭证的文件名，依赖旧名称的配置也要更新。

最后回到[接入客户端](../README.md#接入客户端)，发一条消息确认请求由预期的凭证处理。

## 与原版的区别

对照的是[原版 v0.6.1](https://github.com/ThomasJLasky/cpa-minimax-code/tree/b50bf092e70b96b58fd6d96db951a7be36f07225)。设备码登录、OAuth 续期、Anthropic Messages 转发和每日签到以原作者的代码为基础。当前版本通过 CPA 宿主发送 HTTP 请求，并将流式错误和重试时间交给 CPA 处理。

| 功能 | 原版 v0.6.1 | 本插件 |
| --- | --- | --- |
| 额度 | 签到积分 | 显示套餐档位、到期日、5 小时和周额度及免费和付费积分 |
| 模型 | 支持到 M3.1 Flash | 按账号实时发现官方模型目录、名称和思考强度，仅在查询失败时使用兜底列表 |
| 客户端模型名 | `mm-*` 别名 | 直接沿用 MiniMax Code 官方模型 ID，见[模型表](clients.md#模型) |
| OAuth 入口与凭证 | Provider 为 `minimax-code`，默认文件名难以区分账号 | 国内站和国际站分别登录，凭证 Provider 为 `minimax`，文件名使用站点与账号 ID 的短指纹 |
| 自动签到 | 默认运行 | 可开关、可设置每日签到时间，单个账号出错时只重试该账号 |
| 手动签到 | 可从匿名控制台触发 | 仅提供自动签到，结果写入 CPA 日志 |
| 续期失败处理 | 根据上游错误判断是否需要登录 | 限制 OAuth 请求耗时，避免把代理错误页误判为凭证失效 |
