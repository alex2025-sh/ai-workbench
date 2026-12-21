package bootstrap

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/alex2025-sh/ai-workbench/internal/plugin"
	"github.com/alex2025-sh/ai-workbench/plugins/gift"
	"github.com/alex2025-sh/ai-workbench/plugins/im"
)

// 插件升级删掉了已发布任务类型用到的动作：启动检查要报出来，并指出任务类型。
func TestCheckPlugins(t *testing.T) {
	e := NewTestEnv(t)
	ctx := context.Background()
	if err := e.CheckPlugins(ctx); err != nil {
		t.Fatalf("published examples with the current plugins: %v", err)
	}

	raw, err := os.ReadFile(RepoFile("plugins/gift/manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	var keep []any
	for _, a := range m["actions"].([]any) {
		if a.(map[string]any)["key"] != "gift.submit" {
			keep = append(keep, a)
		}
	}
	m["actions"] = keep
	upgraded, _ := json.Marshal(m)
	g := gift.New(dial(t, e.VipOps))
	g.Manifest = upgraded
	if e.Plugins, err = plugin.New(e.Conn, e.Registry, e.Tasks, e.Assign, e.Now, g, im.New()); err != nil {
		t.Fatal(err)
	}
	err = e.CheckPlugins(ctx)
	if err == nil || !strings.Contains(err.Error(), "vip_large_withdraw: nodes.") || !strings.Contains(err.Error(), "gift.submit") {
		t.Fatalf("want the removed action reported: %v", err)
	}
}
