package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"sync"

	"github.com/enihsyou/cpa-minimax-oauth/assets"
)

type pluginLifecycle struct {
	drainMu    sync.Mutex
	mu         sync.Mutex
	quiescing  bool
	workCtx    context.Context
	workCancel context.CancelFunc
	work       sync.WaitGroup
}

var lifecycle pluginLifecycle

func (l *pluginLifecycle) initLocked() {
	if l.workCtx == nil || l.workCtx.Err() != nil {
		l.workCtx, l.workCancel = context.WithCancel(context.Background())
	}
}

func (l *pluginLifecycle) activate() {
	l.mu.Lock()
	l.quiescing = false
	l.initLocked()
	l.mu.Unlock()
}

func (l *pluginLifecycle) admit(reset bool) (context.Context, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if reset {
		l.quiescing = false
		l.initLocked()
		l.work.Add(1)
		return l.workCtx, true
	}
	if l.quiescing {
		return nil, false
	}
	l.initLocked()
	l.work.Add(1)
	return l.workCtx, true
}

func (l *pluginLifecycle) activeContext() (context.Context, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.quiescing {
		return nil, false
	}
	l.initLocked()
	return l.workCtx, true
}

func (l *pluginLifecycle) spawn(fn func(context.Context)) bool {
	l.mu.Lock()
	if l.quiescing || l.workCtx == nil || l.workCtx.Err() != nil {
		l.mu.Unlock()
		return false
	}
	ctx := l.workCtx
	l.work.Add(1)
	l.mu.Unlock()
	go func() {
		defer l.work.Done()
		fn(ctx)
	}()
	return true
}

// quiescePlugin 拒绝新调用、取消所有在途工作，并等待所有 RPC、流式协程、定时任务
// 与宿主 FFI 回调全部退出后再返回，避免宿主在 dlclose 时仍有活跃回调。
func quiescePlugin() {
	lifecycle.drainMu.Lock()
	defer lifecycle.drainMu.Unlock()

	lifecycle.mu.Lock()
	lifecycle.quiescing = true
	if lifecycle.workCancel != nil {
		lifecycle.workCancel()
	}
	lifecycle.mu.Unlock()

	lifecycle.work.Wait()
	stopCheckinScheduler()
	hostInFlight.Wait()
}

var pluginLogo = "data:image/png;base64," + base64.StdEncoding.EncodeToString(assets.LogoPNG)

// 发布构建由 scripts/build.sh 从 Git 标签注入版本。
var pluginVersion = "0.0.0-dev"

const (
	portalCN     = "minimax-code"
	portalGlobal = "minimax-code-global"
)

func handleMethod(method string, request []byte) ([]byte, error) {
	if method == "plugin.quiesce" || method == "plugin.shutdown" {
		quiescePlugin()
		return okEnvelope(struct{}{})
	}
	ctx, admitted := lifecycle.admit(method == methodPluginRegister)
	if !admitted {
		return errorEnvelopeWithStatus("plugin_quiescing", "plugin is stopping", 503), nil
	}
	defer lifecycle.work.Done()

	switch method {
	case methodAuthLoginStart, methodAuthLoginPoll, methodAuthRefresh, methodModelForAuth, methodQuotaFetch:
		var call struct {
			ID string `json:"host_callback_id"`
		}
		if err := json.Unmarshal(request, &call); err != nil {
			return nil, err
		}
		ctx = context.WithValue(ctx, callbackKey{}, call.ID)
	}

	switch method {
	case methodPluginRegister, methodPluginReconfigure:
		if err := configurePlugin(request); err != nil {
			return nil, err
		}
		return okEnvelope(pluginRegistration())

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
				{"identifier": portalCN, "name": "MiniMax Code OAuth"},
				{"identifier": portalGlobal, "name": "MiniMax Code 国际版 OAuth"},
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
		result, failure := executeWithContext(ctx, req, method == methodExecutorExecuteStream)
		if failure != nil {
			sanitized := *failure
			sanitized.Message = redactText(sanitized.Message)
			return json.Marshal(envelope{Error: &sanitized})
		}
		return okEnvelope(result)
	case methodExecutorCountTokens:
		result, errCount := handleExecutorCountTokensWithContext(ctx, request)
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
	default:
		return errorEnvelope("unknown_method", "unknown method: "+method), nil
	}
}

func pluginRegistration() registration {
	return registration{
		SchemaVersion: schemaVersion,
		Metadata: metadata{
			Name:             "MiniMax OAuth",
			Version:          pluginVersion,
			Author:           "enihsyou",
			GitHubRepository: "https://github.com/enihsyou/cpa-minimax-oauth",
			Logo:             pluginLogo,
			ConfigFields: []configField{
				{Name: "show-credits", Type: "boolean", Default: false, Description: "在额度卡片显示积分余额和签到奖励。关闭时也隐藏积分条和明细。"},
				{Name: "show-credit-bar", Type: "boolean", Default: false, Description: "显示积分条、最早到期时间和 7 天内过期的积分。关闭时只列有余额的免费和付费积分。"},
				{Name: "show-credit-details", Type: "boolean", Default: false, Description: "显示已消耗和累计获得的积分。开启积分条时也列出免费和付费余额。"},
				{Name: "max-concurrency", Type: "integer", Default: defaultMaxConcurrency, Description: "每份凭证允许的并发推理请求数，0 表示不限。"},
				{Name: "auto-checkin", Type: "boolean", Default: true, Description: "每天自动签到，结果写入 CPA 日志并展示在额度视图。"},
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

			QuotaProvider: true,
		},
	}
}
