package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// CPA 的管理路由由所有插件共享。
const managementPrefix = "/plugins/" + pluginID

func handleManagementRegister() (any, error) {
	return managementRegistrationResponse{
		Routes: []managementRoute{
			{Method: "GET", Path: managementPrefix + "/status", Description: "插件状态与签到结果"},
			{Method: "POST", Path: managementPrefix + "/checkin", Description: "立即对全部账号执行签到"},
		},
	}, nil
}

func handleManagement(ctx context.Context, request []byte) (any, error) {
	var req managementRequest
	if errUnmarshal := json.Unmarshal(request, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	rawPath, _, _ := strings.Cut(req.Path, "?")
	path := strings.TrimSuffix(rawPath, "/")
	if idx := strings.LastIndex(path, "/"); idx >= 0 {
		path = path[idx:]
	}
	if path == "" {
		path = "/"
	}

	switch path {
	case "/status":
		return jsonResponse(buildStatus()), nil
	case "/checkin":
		results, errRun := runCheckin(ctx, false)
		if errRun != nil {
			return jsonResponse([]byte(fmt.Sprintf(`{"ok":false,"error":%q}`, errRun.Error()))), nil
		}
		body, _ := json.Marshal(map[string]any{"ok": true, "results": results})
		return jsonResponse(body), nil
	default:
		return managementResponse{
			StatusCode: http.StatusNotFound,
			Headers:    map[string][]string{"Content-Type": {"application/json"}},
			Body:       []byte(fmt.Sprintf(`{"error":"no route for %s"}`, path)),
		}, nil
	}
}

func buildStatus() []byte {
	payload := map[string]any{
		"plugin":  "minimax-cpa-plugin",
		"version": pluginVersion,
		"models":  pluginModels(),
		"checkin": checkinState(),
	}

	body, _ := json.MarshalIndent(payload, "", "  ")
	return body
}

func jsonResponse(body []byte) managementResponse {
	return managementResponse{
		StatusCode: http.StatusOK,
		Headers:    map[string][]string{"Content-Type": {"application/json; charset=utf-8"}},
		Body:       body,
	}
}
