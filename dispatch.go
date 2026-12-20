package main

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
)

// MiniMax 开放平台站点图标，避免管理页面额外请求外部资源。
//
//go:embed assets/minimax.png
var logoPNG []byte

var pluginLogo = "data:image/png;base64," + base64.StdEncoding.EncodeToString(logoPNG)

// 发布构建由 scripts/build.sh 从 Git 标签注入版本。
var pluginVersion = "0.0.0-dev"

const (
	portalCN     = "minimax-code"
	portalGlobal = "minimax-code-global"
)

func handleMethod(method string, request []byte) ([]byte, error) {
	ctx := context.Background()

	switch method {
	case methodPluginRegister, methodPluginReconfigure:
		if err := configurePlugin(request); err != nil {
			return nil, err
		}
		return okEnvelope(pluginRegistration())

	case "plugin.quiesce", "plugin.shutdown":
		stopCheckinScheduler()
		return okEnvelope(struct{}{})

	case methodModelRegister:
		return okEnvelope(modelRegistrationResponse{Provider: providerKey, Models: pluginModels()})
	case methodModelForAuth:
		var req authModelRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, err
		}
		st, err := decodeStorage(req.StorageJSON)
		if err != nil || (req.AuthProvider != "" && req.AuthProvider != providerKey) {
			return okEnvelope(modelResponse{})
		}
		return okEnvelope(modelResponse{Provider: providerKey, Models: modelsForAccount(ctx, st)})
	case methodModelStatic:
		// CPA 以凭证类型查目录，部分管理端则用登录入口名。首项保留执行器的提供商。
		models := pluginModels()
		return okEnvelope(map[string]any{"registrations": []modelResponse{
			{Provider: providerKey, Models: models},
			{Provider: portalCN, Models: models},
			{Provider: portalGlobal, Models: models},
		}})

	case methodAuthIdentifier:
		return okEnvelope(map[string]any{
			"identifier":           portalCN,
			"identifiers":          []string{portalCN, portalGlobal},
			"credential_providers": []string{providerKey},
			"entries": []map[string]string{
				{"identifier": portalCN, "name": "MiniMax Code"},
				{"identifier": portalGlobal, "name": "MiniMax Code Global"},
			},
		})
	case methodAuthParse:
		result, errParse := handleAuthParse(request)
		if errParse != nil {
			return nil, errParse
		}
		return okEnvelope(result)
	case methodAuthLoginStart:
		result, errStart := handleAuthLoginStart(ctx, request)
		if errStart != nil {
			return nil, errStart
		}
		return okEnvelope(result)
	case methodAuthLoginPoll:
		result, errPoll := handleAuthLoginPoll(ctx, request)
		if errPoll != nil {
			return nil, errPoll
		}
		return okEnvelope(result)
	case methodAuthRefresh:
		result, errRefresh := handleAuthRefresh(ctx, request)
		if errRefresh != nil {
			return nil, errRefresh
		}
		return okEnvelope(result)

	case methodExecutorIdentifier:
		return okEnvelope(identifierResponse{Identifier: providerKey})
	case methodExecutorExecute, methodExecutorExecuteStream:
		var req executorRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, err
		}
		if cooldown := weeklyLimitError(req.AuthID); cooldown != nil {
			return json.Marshal(envelope{Error: cooldown})
		}
		execute := handleExecutorExecute
		if method == methodExecutorExecuteStream {
			execute = handleExecutorExecuteStream
		}
		result, err := execute(ctx, req)
		if err != nil {
			return nil, err
		}
		return okEnvelope(result)
	case methodExecutorCountTokens:
		result, errCount := handleExecutorCountTokens(request)
		if errCount != nil {
			return nil, errCount
		}
		return okEnvelope(result)

	case methodQuotaIdentifier:
		return okEnvelope(identifierResponse{Identifier: providerKey})
	case methodQuotaDescribe:
		result, errDescribe := handleQuotaDescribe()
		if errDescribe != nil {
			return nil, errDescribe
		}
		return okEnvelope(result)
	case methodQuotaFetch:
		result, errFetch := handleQuotaFetch(ctx, request)
		if errFetch != nil {
			return nil, errFetch
		}
		return okEnvelope(result)

	case methodManagementRegister:
		result, errRegister := handleManagementRegister()
		if errRegister != nil {
			return nil, errRegister
		}
		return okEnvelope(result)
	case methodManagementHandle:
		result, errHandle := handleManagement(ctx, request)
		if errHandle != nil {
			return nil, errHandle
		}
		return okEnvelope(result)

	default:
		return errorEnvelope("unknown_method", "unknown method: "+method), nil
	}
}

func pluginRegistration() registration {
	return registration{
		SchemaVersion: schemaVersion,
		Metadata: metadata{
			Name:             pluginID,
			Version:          pluginVersion,
			Author:           "enihsyou",
			GitHubRepository: "https://github.com/enihsyou/cpa-minimax-code",
			Logo:             pluginLogo,
			ConfigFields: []configField{
				{Name: "cooldown-on-weekly-limit", Type: "boolean", Default: false, Description: "刷新额度确认周额度耗尽后，下次请求时按模型冷却至周重置。期间也会阻止免费和付费积分。"},
				{Name: "show-credit-details", Type: "boolean", Default: false, Description: "刷新额度时展示免费、付费、消耗、累计和批次等积分明细。"},
				{Name: "max-concurrency", Type: "integer", Default: defaultMaxConcurrency, Description: "每份凭证允许的并发推理请求数，0 表示不限。"},
				{Name: "auto-checkin", Type: "boolean", Default: true, Description: "每天自动签到。关闭后仍可通过管理 API 手动签到。"},
				{Name: "checkin-time", Type: "string", Default: defaultCheckinTime, Description: "每日签到时间，按北京时间填写，格式为 HH:MM，例如 08:30。"},
			},
		},
		Capabilities: registrationCaps{
			ModelProvider:         true,
			AuthProvider:          true,
			Executor:              true,
			ExecutorModelScope:    "both",
			ExecutorInputFormats:  []string{"anthropic"},
			ExecutorOutputFormats: []string{"anthropic"},
			ManagementAPI:         true,
			QuotaProvider:         true,
		},
	}
}
