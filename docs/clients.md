# 客户端配置与模型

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

**关于内置 Web Search**：MiniMax Code 接入 CPA 后，仅推理请求经过网关。内置的 `web_search` 会直接调用 MiniMax 的 Matrix MCP 接口（不走 CPA，也不回退到 Anthropic 服务端搜索），未登录时调用会返回 `MATRIX_TOOL_AUTH_REQUIRED`。如需使用内置 `web_search`，请在 MiniMax Code 中独立执行 `/login` 完成 OAuth 登录（与 CPA 各自持有独立会话，不要复制凭证文件）；如不希望在本机登录，可改接外部搜索 MCP，或通过 `MATRIX_BASE_URL` 与 `MATRIX_TOKEN` 指向自定义 Matrix 后端。内置 `web_fetch` 直接从本机发起 HTTP 请求，不受登录状态影响。

通过 T3 Code 的 ACP 使用时，修改配置后重新启动 MCode 会话。`limit.context` 设置默认窗口，`contextWindowOptions` 提供可选窗口。示例为 M4 和 DeepSeek Flash 配置了 400K 和 1M，为 M3.1 Flash 配置了 512K 和 1M。选择 1M 可能消耗更多额度。三个模型均通过 `thinking.effortOptions` 选择思考强度。`limit.output` 沿用 MCode 的默认设置（128,000 Token），可在下表所列上限内调整。

## 接入 Claude Code

将 CPA 地址和 **CPA 客户端密钥**分别设为环境变量 `CPA_URL`（例如 `http://127.0.0.1:8317`）和 `CPA_API_KEY`。

```bash
ANTHROPIC_BASE_URL="$CPA_URL" ANTHROPIC_AUTH_TOKEN="$CPA_API_KEY" \
  claude --model MiniMax-M3.1-Flash
```

## 模型

**MiniMax Code 和订阅 API 的可用模型有差异。** 国内站实测的 MiniMax Code 目录提供 M4、DeepSeek Flash、M3.1 Flash 和 M3。订阅 API 还提供 M2.7 和 M2.7 Highspeed，这两个模型未出现在此次 OAuth 目录中。需要继续使用它们时，可在 CPA 的 API Key 渠道单独保留这两个模型的映射。

CPA 加载凭证时，插件向 MiniMax Code 查询该账号的聊天模型、输入类型和思考强度，过滤已停用及非文本输出模型。目录按会话缓存，过期后由 CPA 下次查询时更新。上游查询失败时使用下表中的内置列表。

插件不添加模型前缀。需要区分多个渠道的同名模型时，请在 CPA 中为凭证设置前缀。

表中列出插件声明的最大 Token 数。客户端的默认窗口可能更小，例如 M4 默认 400K，可选 1M。账号目录可能只包含表中部分模型，也可能出现尚未列入表格的新模型。

| 客户端模型 ID | 原版别名 | 上下文 | 最大输出 |
| --- | --- | ---: | ---: |
| `MiniMax-M4` | — | 1,000,000 | 262,144 |
| `DeepSeek-Flash` | — | 1,000,000 | 393,216 |
| `MiniMax-M3.1-Flash` | `mm-m3.1-flash` | 1,000,000 | 512,000 |
| `MiniMax-M3` | `mm-m3` | 1,000,000 | 512,000 |

插件直接沿用 MiniMax Code 目录返回的模型 ID、显示名与参数，不做硬编码改名。如果上游返回了其他模型，插件会拒绝响应，客户端错误中会显示 `model_mismatch`。在 CPA 日志中搜索 `minimax upstream rejected request` 可定位被拒绝的请求。
