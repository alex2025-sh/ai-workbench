package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/alex2025-sh/ai-workbench/internal/plugin"
	"github.com/alex2025-sh/ai-workbench/internal/source"
	"github.com/alex2025-sh/ai-workbench/internal/task"
	"github.com/alex2025-sh/ai-workbench/plugins/gift"
	"github.com/alex2025-sh/ai-workbench/plugins/im"
)

// 插件升级把一个参数改成了必填，已发布的节点没有绑定它：
//   - 启动检查报出来，包括只剩进行中任务的旧版本，但不阻止启动；
//   - 运行时只停用对不上的那个插件，同一节点上的其他插件和任务本身照常工作。
func TestPluginUpgrade(t *testing.T) {
	e := NewTestEnv(t)
	ctx := context.Background()
	if issues, err := e.CheckPlugins(ctx); err != nil || len(issues) != 0 {
		t.Fatalf("published examples with the current plugins: %v %v", issues, err)
	}

	// v1 上有一个进行中的任务；随后 Admin 发布 v2，去掉了礼物插件
	if _, err := e.Sources.Push(ctx, source.Envelope{TaskType: "vip_large_withdraw", Key: "W1", Op: source.OpUpsert, OccurredAt: 1,
		Fields: []byte(`{"uid":"10000001","site_id":"BYBIT"}`)}); err != nil {
		t.Fatal(err)
	}
	v1, err := e.Registry.Version(ctx, "vip_large_withdraw", 1)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(v1.Body, &body); err != nil {
		t.Fatal(err)
	}
	node := body["nodes"].([]any)[0].(map[string]any)
	node["plugins"] = node["plugins"].([]any)[1:] // 只留 IM
	raw, _ := json.Marshal(body)
	if _, issues, err := e.Registry.PublishBody(ctx, raw, "admin", e.Now()); err != nil || len(issues) != 0 {
		t.Fatalf("publish v2: %v %v", issues, err)
	}

	// 插件升级：发放逻辑改为必填，v1 的节点没有绑定它
	m, err := os.ReadFile(RepoFile("plugins/gift/manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var mm map[string]any
	if err := json.Unmarshal(m, &mm); err != nil {
		t.Fatal(err)
	}
	for _, a := range mm["actions"].([]any) {
		if a := a.(map[string]any); a["key"] == "gift.submit" {
			for _, p := range a["params"].([]any) {
				if p := p.(map[string]any); p["name"] == "distribute_logic" {
					p["required"] = true
				}
			}
		}
	}
	upgraded, _ := json.Marshal(mm)
	g := gift.New(dial(t, e.VipOps))
	g.Manifest = upgraded
	if e.Plugins, err = plugin.New(e.Conn, e.Registry, e.Tasks, e.Assign, e.Now, g, im.New()); err != nil {
		t.Fatal(err)
	}

	issues, err := e.CheckPlugins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, is := range issues {
		paths = append(paths, is.Path+" "+is.Message)
	}
	got := strings.Join(paths, "\n")
	if !strings.Contains(got, "vip_large_withdraw v1: nodes.0.plugins.0") || !strings.Contains(got, "发放逻辑") || strings.Contains(got, "vip_large_withdraw v2") {
		t.Fatalf("want only the old version with an open task reported:\n%s", got)
	}

	// 运行时：v1 任务上礼物按钮消失、调用被拒绝；IM 照常
	tasks, err := e.Tasks.ListTracked(ctx, "vip_large_withdraw")
	if err != nil || len(tasks) != 1 || tasks[0].TypeVersion != 1 {
		t.Fatalf("tracked = %v %v", tasks, err)
	}
	tk := tasks[0]
	def, err := e.Registry.Load(ctx, tk.TaskType, tk.TypeVersion)
	if err != nil {
		t.Fatal(err)
	}
	n, _, _ := def.Node(tk.NodeID)
	acts := e.Plugins.TaskActions(n)
	if len(acts) != 1 || acts[0].Action != "im.open" {
		t.Fatalf("task actions = %v", acts)
	}
	who := plugin.Caller{User: tk.AssigneeID}
	if _, err := e.Plugins.Open(ctx, who, plugin.Origin{TaskID: tk.ID}, "gift.submit"); !errors.Is(err, plugin.ErrMisconfigured) || !errors.Is(err, task.ErrState) {
		t.Fatalf("the disabled plugin: %v", err)
	}
	if _, err := e.Plugins.Open(ctx, who, plugin.Origin{TaskID: tk.ID}, "im.open"); err != nil {
		t.Fatalf("IM must keep working: %v", err)
	}
	if _, err := e.Plugins.Invoke(ctx, who, plugin.Invocation{Origin: plugin.Origin{TaskID: tk.ID}, Action: "gift.options", Input: []byte(`{"site_id":"EU"}`)}); !errors.Is(err, task.ErrState) {
		t.Fatalf("a panel action of the disabled plugin: %v", err)
	}
}
