// Package im 是 IM 的清单。纯界面插件：后端没有任何代码。
package im

import (
	_ "embed"

	"github.com/alex2025-sh/ai-workbench/internal/plugin"
)

//go:embed manifest.json
var manifest []byte

// New 创建插件。
func New() plugin.Plugin { return plugin.Plugin{Manifest: manifest} }
