package main

import (
	"regexp"
	"strings"
)

var (
	bearerSecretRe = regexp.MustCompile(`(?i)bearer[ \t]+[^\s,"']+`)
	apiKeySecretRe = regexp.MustCompile(`(?i)(x-api-key["']?[ \t]*[:=][ \t"']*)[A-Za-z0-9_\-.+/=]+`)
	querySecretRe  = regexp.MustCompile(`(?i)([?&](?:api[_-]?key|key|access[_-]?token|refresh[_-]?token|token)=)[^\s&"']+`)
)

// redactText 在替换已知凭证的同时，按模式兜底剥离 Bearer、x-api-key 和 URL 查询串里的令牌。
// 替换结果幂等，可在错误与日志出口重复调用。
func redactText(text string, secrets ...string) string {
	if text == "" {
		return ""
	}
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[REDACTED]")
		}
	}
	text = bearerSecretRe.ReplaceAllString(text, "Bearer [REDACTED]")
	text = apiKeySecretRe.ReplaceAllString(text, "${1}[REDACTED]")
	return querySecretRe.ReplaceAllString(text, "${1}[REDACTED]")
}

func redactLogValue(text string, secrets ...string) string {
	text = redactText(text, secrets...)
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 200 {
		text = text[:200] + "..."
	}
	return text
}

func redactFields(fields map[string]any) map[string]any {
	if len(fields) == 0 {
		return fields
	}
	out := make(map[string]any, len(fields))
	for k, v := range fields {
		if s, ok := v.(string); ok {
			out[k] = redactText(s)
		} else {
			out[k] = v
		}
	}
	return out
}
