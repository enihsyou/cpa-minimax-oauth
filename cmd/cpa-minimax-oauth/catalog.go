package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

type catalogModel struct {
	Name       string
	Enabled    *bool
	Limit      struct{ Context, Output int64 }
	Modalities struct{ Input, Output []string }
	Windows    []int64               `json:"context_window_options"`
	Efforts    []string              `json:"effort_options"`
	Thinking   struct{ Mode string } `json:"thinking_config"`
}

type catalogConfig struct {
	Order  []string `json:"model_order"`
	Models map[string]catalogModel
}

func (c catalogConfig) chatModels() []modelInfo {
	var out []modelInfo
	// model_order 只指定顺序，未列出的新模型也要注册。
	for _, id := range append(slices.Clone(c.Order), slices.Sorted(maps.Keys(c.Models))...) {
		m, ok := c.Models[id]
		delete(c.Models, id)
		if !ok || id == "" || m.Enabled != nil && !*m.Enabled || len(m.Modalities.Output) > 0 && !slices.Contains(m.Modalities.Output, "text") {
			continue
		}
		if slices.ContainsFunc([]string{"image", "video", "speech", "music", "audio", "hailuo", "embed", "rerank", "tts"}, func(kind string) bool { return strings.Contains(strings.ToLower(id), kind) }) {
			continue
		}
		spec := modelSpec{ID: id, Display: firstNonEmpty(m.Name, id), Context: m.Limit.Context, MaxOut: m.Limit.Output}
		for _, window := range m.Windows {
			spec.Context = max(spec.Context, window)
		}
		info := spec.info()
		info.SupportedInputModalities = m.Modalities.Input
		info.SupportedOutputModalities = m.Modalities.Output
		mode := m.Thinking.Mode
		if mode != "forced_off" && (len(m.Efforts) > 0 || mode == "switchable" || mode == "forced_on") {
			info.Thinking = &thinkingSupport{Levels: slices.DeleteFunc(m.Efforts, func(e string) bool { return e == "default" }), ZeroAllowed: mode == "switchable"}
		}
		out = append(out, info)
	}
	return out
}

type cachedCatalog struct {
	models    []modelInfo
	expiresAt time.Time
}

var (
	catalogMu  sync.Mutex
	catalogs   = map[[32]byte]cachedCatalog{}
	catalogNow = time.Now
)

func loadCatalog(key [32]byte) ([]modelInfo, bool) {
	now := catalogNow()
	catalogMu.Lock()
	defer catalogMu.Unlock()
	entry, ok := catalogs[key]
	if !ok {
		return nil, false
	}
	if !now.Before(entry.expiresAt) {
		delete(catalogs, key)
		return nil, false
	}
	return entry.models, true
}

func storeCatalog(key [32]byte, models []modelInfo, ttl time.Duration) {
	now := catalogNow()
	catalogMu.Lock()
	defer catalogMu.Unlock()
	// access_token 会定期轮换，写入时顺手回收已过期的旧 key，避免内存只增不减。
	for k, entry := range catalogs {
		if !now.Before(entry.expiresAt) {
			delete(catalogs, k)
		}
	}
	catalogs[key] = cachedCatalog{models: models, expiresAt: now.Add(ttl)}
}

func clearCatalogs() {
	catalogMu.Lock()
	clear(catalogs)
	catalogMu.Unlock()
}

func logCatalogFallback(ctx context.Context, region string, status int, reason string) {
	callbackID, _ := ctx.Value(callbackKey{}).(string)
	fields := map[string]any{"region": region, "status": status, "reason": reason}
	hostLog(callbackID, "warn", fmt.Sprintf("minimax catalog fallback region=%s status=%d reason=%s", region, status, reason), fields)
}

func modelsForAccount(ctx context.Context, st storage) []modelInfo {
	key := sha256.Sum256([]byte(st.Region + "\x00" + st.AccessToken))
	if cached, ok := loadCatalog(key); ok {
		return cached
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	site := siteFor(st.Region)
	region := "cn"
	if langFor(st.Region) == "en" {
		region = "en"
	}
	target := strings.TrimSuffix(site.llm, "/llm/v1") + "/models?region=" + region + "&buildEnv=prod"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		logCatalogFallback(ctx, region, 0, "request_build_failed")
		return pluginModels()
	}
	req.Header.Set("Authorization", "Bearer "+st.AccessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		logCatalogFallback(ctx, region, 0, "request_failed")
		return pluginModels()
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		logCatalogFallback(ctx, region, resp.StatusCode, "http_status")
		return pluginModels()
	}
	var snapshot struct {
		TTL       int `json:"ttlSeconds"`
		Providers []struct {
			ProviderID string
			Config     catalogConfig
		}
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&snapshot) != nil {
		logCatalogFallback(ctx, region, resp.StatusCode, "decode_failed")
		return pluginModels()
	}
	for _, p := range snapshot.Providers {
		if p.ProviderID != "minimax" || p.Config.Models == nil {
			continue
		}
		models := p.Config.chatModels()
		ttl := snapshot.TTL
		if ttl <= 0 {
			ttl = 300
		}
		storeCatalog(key, models, time.Duration(min(ttl, 3600))*time.Second)
		return models
	}
	logCatalogFallback(ctx, region, resp.StatusCode, "provider_missing")
	return pluginModels()
}
