package platform

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"bywork.internal/pluginruntime/contract"
	"bywork.internal/pluginruntime/plugins"
	"bywork.internal/pluginruntime/registry"
	"bywork.internal/pluginruntime/runtime"
)

func codes(ps []registry.Problem) string {
	var s []string
	for _, p := range ps {
		s = append(s, p.Code)
	}
	return strings.Join(s, ",")
}

// patch edits a manifest as JSON.
func patch(t *testing.T, raw []byte, f func(m map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	f(m)
	b, _ := json.Marshal(m)
	return b
}

func contributes(m map[string]any) map[string]any { return m["contributes"].(map[string]any) }

func TestRegistryRejectsUnsafeOrBrokenPackages(t *testing.T) {
	p := newPlatform(t)
	newGiftService(t, p)
	gift := plugins.Manifest("request-gift", nil)
	cases := map[string]struct {
		raw  []byte
		want string
	}{
		"write tool callable by agent": {patch(t, gift, func(m map[string]any) {
			caps := contributes(m)["capabilities"].([]any)
			caps = append(caps, map[string]any{"name": "request_gift.submit", "description": "submit", "input_schema": map[string]any{"type": "object"}, "side_effect": "write", "callable_by": []string{"agent"}, "endpoint": "inproc:request-gift"})
			contributes(m)["capabilities"] = caps
		}), "write_callable_by_agent"},
		"uppercase task type binding (as in today's plugin.json)": {patch(t, gift, func(m map[string]any) {
			m["bindings"].(map[string]any)["taskTypes"] = []string{"VIP_CASE_CREATED"}
		}), "bad_task_type_ref"},
		"capability outside the plugin namespace": {patch(t, gift, func(m map[string]any) {
			caps := contributes(m)["capabilities"].([]any)
			caps[0].(map[string]any)["name"] = "vip_ops.get_prefill_context"
		}), "namespace"},
		"nested form": {patch(t, gift, func(m map[string]any) {
			contributes(m)["forms"] = map[string]any{"bad": map[string]any{"type": "object", "properties": map[string]any{"items": map[string]any{"type": "array"}}}}
		}), "form"},
		"workflow starts a human-only process without confirm_by": {patch(t, gift, func(m map[string]any) {
			tt := contributes(m)["taskTypes"].([]any)[0].(map[string]any)
			for _, n := range tt["workflow"].(map[string]any)["nodes"].([]any) {
				if n.(map[string]any)["id"] == "gift" {
					delete(n.(map[string]any)["config"].(map[string]any), "confirm_by")
				}
			}
		}), "confirm_required"},
		"workflow calls a capability nobody registered": {patch(t, plugins.Manifest("appeal-recheck", nil), func(m map[string]any) {
			tt := contributes(m)["taskTypes"].([]any)[0].(map[string]any)
			for _, n := range tt["workflow"].(map[string]any)["nodes"].([]any) {
				if n.(map[string]any)["id"] == "check" {
					n.(map[string]any)["config"].(map[string]any)["skill"] = "appeal.get_history"
				}
			}
		}), "unknown_capability"},
		"unwired port": {patch(t, plugins.Manifest("appeal-recheck", nil), func(m map[string]any) {
			wf := contributes(m)["taskTypes"].([]any)[0].(map[string]any)["workflow"].(map[string]any)
			edges := wf["edges"].([]any)
			wf["edges"] = edges[:3] // drop pending.default and remind_rm.next
		}), "unwired_port"},
	}
	for name, c := range cases {
		p := newPlatform(t)
		newGiftService(t, p)
		v, err := p.Reg.Submit(c.raw, "dev-lee")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if v.State != registry.StateRejected || !strings.Contains(codes(v.Problems), c.want) {
			t.Errorf("%s: state=%s problems=%v, want %s", name, v.State, v.Problems, c.want)
		}
	}
}

func TestReviewApprovalAndPublish(t *testing.T) {
	p := newPlatform(t)
	v, err := p.Reg.Submit(plugins.Manifest("overdue-reminder", nil), "dev-lee")
	if err != nil || v.State != registry.StateDraft {
		t.Fatalf("%v %s %v", err, v.State, v.Problems)
	}
	if _, err := p.Reg.Publish("overdue-reminder", "1.0.0"); err == nil {
		t.Fatal("a draft must not publish")
	}
	if err := p.Reg.Approve("overdue-reminder", "1.0.0", "dev-lee"); err == nil {
		t.Fatal("the author must not approve their own version")
	}
	if err := p.Reg.Approve("overdue-reminder", "1.0.0", "lead-wu"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Reg.Publish("overdue-reminder", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Reg.Submit(plugins.Manifest("overdue-reminder", nil), "dev-lee"); err == nil {
		t.Fatal("the same version must not be submitted twice")
	}
}

// A new version that adds a tool: the tool starts off, sessions already open
// keep their pinned version, and rollback restores the previous version.
func TestNewToolsStartOffAndSessionsStayPinned(t *testing.T) {
	p := newPlatform(t)
	url := startVIPInsight(t)
	install(t, p, vipInsight(url))
	p.Reg.Enable("vip-insight", registry.Scope{Kind: registry.ScopeUser, ID: "rm-amy"})
	chat := registry.Session{Org: "o1", User: "rm-amy", Entry: "chat"}
	before := p.Reg.Activate(chat)
	if len(before.Plugins) != 1 || before.Plugins[0].Version != "1.0.0" || !before.HasAgentTool("vip_insight.get_profile") {
		t.Fatalf("activation %+v", before)
	}

	v2 := patch(t, vipInsight(url), func(m map[string]any) {
		m["version"] = "1.1.0"
		caps := contributes(m)["capabilities"].([]any)
		caps = append(caps, map[string]any{"name": "vip_insight.get_recent_trades", "description": "最近交易笔数", "input_schema": map[string]any{"type": "object", "properties": map[string]any{"uid": map[string]any{"type": "string"}}}, "side_effect": "read", "callable_by": []string{"agent", "workflow"}, "endpoint": url})
		contributes(m)["capabilities"] = caps
	})
	_, diff := install(t, p, v2)
	if strings.Join(diff.Added, ",") != "vip_insight.get_recent_trades" {
		t.Fatalf("diff %+v", diff)
	}
	if before.Plugins[0].Version != "1.0.0" {
		t.Fatal("an open session must keep its version")
	}
	after := p.Reg.Activate(chat)
	if after.Plugins[0].Version != "1.1.0" || after.HasAgentTool("vip_insight.get_recent_trades") {
		t.Fatalf("new tool must start off: %+v", after.AgentTools)
	}
	ctx := context.Background()
	if _, err := p.Router.Call(ctx, contract.CallerWorkflow, nil, "vip_insight.get_recent_trades", mustJSON(map[string]string{"uid": "U1"}), "k", contract.Actor{ID: "workflow", Kind: "system"}); !errors.Is(err, runtime.ErrDenied) {
		t.Fatalf("a tool that is off must not be callable: %v", err)
	}
	if err := p.Reg.EnableTool("vip-insight", "1.1.0", "vip_insight.get_recent_trades", true); err != nil {
		t.Fatal(err)
	}
	if !p.Reg.Activate(chat).HasAgentTool("vip_insight.get_recent_trades") {
		t.Fatal("admin turned the tool on")
	}
	if cur, err := p.Reg.Rollback("vip-insight"); err != nil || cur != "1.0.0" {
		t.Fatalf("rollback %s %v", cur, err)
	}
	if p.Reg.Activate(chat).HasAgentTool("vip_insight.get_recent_trades") {
		t.Fatal("rolled back to 1.0.0, which has no such tool")
	}
}

// Activation decides per session which plugins and tools the model sees.
func TestActivationAndAgentToolBoundary(t *testing.T) {
	p := newPlatform(t)
	newGiftService(t, p)
	install(t, p, plugins.Manifest("request-gift", nil))
	install(t, p, vipInsight(startVIPInsight(t)))

	// Not turned on anywhere, plain chat: nothing is active.
	if a := p.Reg.Activate(registry.Session{User: "rm-amy", Entry: "chat"}); len(a.Plugins) != 0 {
		t.Fatalf("nothing should be active: %+v", a.Plugins)
	}
	// A VIP birthday task forces request-gift on, whatever the user turned on.
	task := registry.Session{User: "rm-amy", TaskType: "vip_birthday", Entry: "task_panel"}
	a := p.Reg.Activate(task)
	if len(a.Plugins) != 1 || a.Plugins[0].Name != "request-gift" || !a.Plugins[0].Forced || a.Plugins[0].Level != 4 {
		t.Fatalf("activation %+v", a.Plugins)
	}
	var names []string
	for _, c := range a.AgentTools {
		names = append(names, c.Name)
		if c.SideEffect == contract.SideEffectWrite {
			t.Fatalf("write tool exposed to the agent: %s", c.Name)
		}
	}
	if len(names) != 4 {
		t.Fatalf("agent tools %v", names)
	}
	if len(a.UITools) != 1 || a.UITools[0].Name != "request_gift.get_request_progress" {
		t.Fatalf("ui tools %+v", a.UITools)
	}
	if len(a.Skills) != 1 || a.Skills[0].Body != "" {
		t.Fatalf("skills must carry only descriptions until used: %+v", a.Skills)
	}
	body, err := p.Reg.SkillBody(a, "request_gift.request-gift")
	if err != nil || !strings.Contains(body, "提交只能由 RM") {
		t.Fatalf("skill body %q %v", body, err)
	}
	// The agent can call a tool in its activation and nothing else.
	ctx := context.Background()
	agent := contract.Actor{ID: "rm-amy", Kind: "agent"}
	if _, err := p.Router.Call(ctx, contract.CallerAgent, &a, "request_gift.preview_eligibility", mustJSON(map[string]string{"task_id": "T1", "gift_type": "BIRTHDAY"}), "k1", agent); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Router.Call(ctx, contract.CallerAgent, &a, "vip_insight.get_profile", mustJSON(map[string]string{"uid": "U1"}), "k2", agent); !errors.Is(err, runtime.ErrDenied) {
		t.Fatalf("vip-insight is not active in this session: %v", err)
	}
	if _, err := p.Router.Call(ctx, contract.CallerWorkflow, nil, "request_gift.save_draft", mustJSON(map[string]any{"task_id": "T1", "fields": map[string]any{}}), "k3", agent); !errors.Is(err, runtime.ErrDenied) {
		t.Fatalf("save_draft is agent-only: %v", err)
	}
	// Turned on for the user, vip-insight shows up in chat.
	p.Reg.Enable("vip-insight", registry.Scope{Kind: registry.ScopeUser, ID: "rm-amy"})
	if a := p.Reg.Activate(registry.Session{User: "rm-amy", Entry: "chat"}); len(a.Plugins) != 1 || a.Plugins[0].Name != "vip-insight" {
		t.Fatalf("activation %+v", a.Plugins)
	}
	// ...but not from an entry it did not declare.
	if a := p.Reg.Activate(registry.Session{User: "rm-amy", Entry: "task_action"}); len(a.Plugins) != 0 {
		t.Fatalf("activation %+v", a.Plugins)
	}
}

func registryTaskSession(taskType string) registry.Session {
	return registry.Session{User: "rm-amy", TaskType: taskType, Entry: "task_panel"}
}
