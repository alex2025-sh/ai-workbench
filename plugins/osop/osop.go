// Package osop 是查询类插件的示例：清单 + 一个 Read 方法。数据为模拟，接入真实 OSOP 时只换 Read 的实现。
package osop

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/alex2025-sh/ai-workbench/internal/plugin"
)

//go:embed manifest.json
var manifest []byte

// New 创建插件。
func New() plugin.Plugin { return plugin.Plugin{Manifest: manifest, Reader: connector{}} }

// Record 是一条业务记录。金额用字符串，不经过浮点数。
type Record struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Amount string `json:"amount"`
	Status string `json:"status"`
	At     string `json:"at"`
}

type connector struct{}

// Read 实现 plugin.Reader。uid 由网关按任务绑定填入，前端改不了。
func (connector) Read(_ context.Context, _ string, in plugin.Form) (any, error) {
	uid := fmt.Sprint(in["uid"])
	if in["uid"] == nil || uid == "" {
		return nil, plugin.Invalidf("缺少用户 UID")
	}
	records := []Record{
		{ID: "W-" + uid + "-03", Kind: "提现", Amount: "32000.10 USDT", Status: "已完成", At: "2026-12-19 09:12"},
		{ID: "W-" + uid + "-02", Kind: "提现", Amount: "20000.00 USDT", Status: "已完成", At: "2026-12-18 22:40"},
		{ID: "D-" + uid + "-01", Kind: "充值", Amount: "50000.00 USDT", Status: "已完成", At: "2026-12-02 11:05"},
	}
	if kind, _ := in["kind"].(string); kind != "" {
		var out []Record
		for _, r := range records {
			if r.Kind == kind {
				out = append(out, r)
			}
		}
		records = out
	}
	return map[string]any{"uid": uid, "records": records}, nil
}
