package assets

import _ "embed"

// LogoPNG 是 MiniMax 开放平台站点图标，避免管理页面额外请求外部资源。
//
//go:embed minimax.png
var LogoPNG []byte
