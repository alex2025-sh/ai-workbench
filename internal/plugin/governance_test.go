package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alex2025-sh/ai-workbench/internal/directory"
	"github.com/alex2025-sh/ai-workbench/internal/model"
	"github.com/alex2025-sh/ai-workbench/internal/task"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
)

type stubRequester struct{}

func (stubRequester) Prepare(_ context.Context, f Form, _ time.Time) (Form, error) { return f, nil }
func (stubRequester) TaskFields(Request) map[string]any                            { return nil }
func (stubRequester) Dispatch(context.Context, Request) (string, error)            { return "", nil }
func (stubRequester) Sync(context.Context, Request) (Progress, error)              { return Progress{}, nil }

type stubReader struct{}

func (stubReader) Read(context.Context, string, Form) (any, error) { return nil, nil }

func giftManifest(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../plugins/gift/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// edit 修改清单 JSON 后重新解析。
func edit(t *testing.T, raw []byte, f func(m map[string]any)) *Manifest {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	f(m)
	b, _ := json.Marshal(m)
	out, err := ParseManifest(b)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func actionsOf(m map[string]any) []any { return m["actions"].([]any) }

func actionIn(m map[string]any, key string) map[string]any {
	for _, a := range actionsOf(m) {
		if a.(map[string]any)["key"] == key {
			return a.(map[string]any)
		}
	}
	return nil
}

func TestDiffManifests(t *testing.T) {
	raw := giftManifest(t)
	old, err := ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if d := Diff(old, old); d.Breaking() || len(d.AddedActions) > 0 {
		t.Fatalf("same manifest: %+v", d)
	}
	// 只加动作：不破坏已发布的任务类型。
	added := edit(t, raw, func(m map[string]any) {
		m["actions"] = append(actionsOf(m), map[string]any{"key": "gift.history", "label": "近期礼物", "risk": "read", "expose": []string{"panel"}, "handler": "connector:read"})
	})
	if d := Diff(old, added); d.Breaking() || !slices.Equal(d.AddedActions, []string{"gift.history"}) {
		t.Fatalf("added: %+v", d)
	}
	// 删动作、删参数、加必填参数、改结果、删状态、read 改 commit：都要报出来。
	cur := edit(t, raw, func(m map[string]any) {
		var keep []any
		for _, a := range actionsOf(m) {
			if a.(map[string]any)["key"] != "gift.withdraw" {
				keep = append(keep, a)
			}
		}
		m["actions"] = keep
		sub := actionIn(m, "gift.submit")
		var params []any
		for _, p := range sub["params"].([]any) {
			if p.(map[string]any)["name"] != "remark" {
				params = append(params, p)
			}
		}
		sub["params"] = append(params, map[string]any{"name": "vip_level", "label": "VIP 等级", "required": true})
		actionIn(m, "gift.approve")["outcome"] = "passed"
		actionIn(m, "gift.options")["risk"] = "commit"
		delete(m["object"].(map[string]any)["statuses"].(map[string]any), "partial")
	})
	d := Diff(old, cur)
	if !d.Breaking() ||
		!slices.Equal(d.RemovedActions, []string{"gift.withdraw"}) ||
		!slices.Equal(d.RemovedParams, []string{"gift.submit.remark"}) ||
		!slices.Equal(d.NewRequired, []string{"gift.submit.vip_level"}) ||
		!slices.Equal(d.RemovedOutcomes, []string{"gift.approve.approved"}) ||
		!slices.Equal(d.RiskRaised, []string{"gift.options"}) ||
		!slices.Equal(d.RemovedStatuses, []string{"partial"}) {
		t.Fatalf("diff %+v", d)
	}
}

// 插件升级删掉了已发布任务类型用到的动作和参数：启动检查要指出是哪个任务类型的哪个节点。
func TestCheckPublished(t *testing.T) {
	raw := giftManifest(t)
	node := tasktype.Node{ID: "rm", Plugins: []tasktype.NodePlugin{{
		Plugin: "gift", Actions: []string{"gift.submit", "gift.withdraw"},
		Bind: map[string]tasktype.Binding{"user_ids": {From: tasktype.BindField, Value: "uid"}, "remark": {From: tasktype.BindConst, Value: "关怀"}},
		On:   map[string]string{"submitted": tasktype.MoveStay},
	}}}
	published := []*tasktype.TaskType{{Key: "vip_large_withdraw", Nodes: []tasktype.Node{node}}}

	s, err := New(nil, nil, nil, nil, nil, Plugin{Manifest: raw, Requester: stubRequester{}, Reader: stubReader{}})
	if err != nil {
		t.Fatal(err)
	}
	if issues := s.CheckPublished(published); len(issues) != 0 {
		t.Fatalf("current manifest: %v", issues)
	}
	upgraded := edit(t, raw, func(m map[string]any) {
		var keep []any
		for _, a := range actionsOf(m) {
			if a.(map[string]any)["key"] != "gift.withdraw" {
				keep = append(keep, a)
			}
		}
		m["actions"] = keep
		sub := actionIn(m, "gift.submit")
		var params []any
		for _, p := range sub["params"].([]any) {
			if p.(map[string]any)["name"] != "remark" {
				params = append(params, p)
			}
		}
		sub["params"] = params
	})
	b, _ := json.Marshal(upgraded)
	s2, err := New(nil, nil, nil, nil, nil, Plugin{Manifest: b, Requester: stubRequester{}, Reader: stubReader{}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, is := range s2.CheckPublished(published) {
		got = append(got, is.Path)
	}
	want := []string{"vip_large_withdraw: nodes.0.plugins.0.actions.1", "vip_large_withdraw: nodes.0.plugins.0.bind.remark"}
	if !slices.Equal(got, want) {
		t.Fatalf("issues %v, want %v", got, want)
	}
}

// AI 只能调用查询动作；提交、审批、打开界面都只能由人在界面上操作。
func TestAgentBoundary(t *testing.T) {
	s, err := New(nil, nil, nil, nil, nil, Plugin{Manifest: giftManifest(t), Requester: stubRequester{}, Reader: stubReader{}})
	if err != nil {
		t.Fatal(err)
	}
	node := tasktype.Node{ID: "rm", Plugins: []tasktype.NodePlugin{{Plugin: "gift", Actions: []string{"gift.submit", "gift.review", "gift.options"},
		Bind: map[string]tasktype.Binding{"user_ids": {From: tasktype.BindField, Value: "uid"}}}}} // 配置完整，否则整个插件停用
	if broken := (tasktype.Node{ID: "x", Plugins: []tasktype.NodePlugin{{Plugin: "gift", Actions: []string{"gift.options"}, Bind: map[string]tasktype.Binding{"nope": {From: "const", Value: "1"}}}}}); len(s.AgentActions(broken)) != 0 {
		t.Fatal("a misconfigured plugin must not be offered to AI")
	}
	agent := s.AgentActions(node)
	if len(agent) != 1 || agent[0].Action != "gift.options" {
		t.Fatalf("agent actions %+v", agent)
	}
	ai := Caller{User: "rm.alice@example.com", Agent: true}
	for _, key := range []string{"gift.submit", "gift.approve", "gift.review"} {
		_, err := s.Invoke(context.Background(), ai, Invocation{Action: key, IdemKey: "k1", Input: []byte(`{}`)})
		if !errors.Is(err, task.ErrForbidden) || !strings.Contains(err.Error(), key) {
			t.Errorf("%s by AI: %v", key, err)
		}
	}
}

// 审批流程任务类型不能启用「已处理」「无需处理」；发起申请的节点可以按单据最终结果配置走向。
func TestFlowTypeAndPhaseOutcomes(t *testing.T) {
	s, err := New(nil, nil, nil, nil, nil, Plugin{Manifest: giftManifest(t), Requester: stubRequester{}, Reader: stubReader{}})
	if err != nil {
		t.Fatal(err)
	}
	review := []tasktype.NodePlugin{{Plugin: "gift", Actions: []string{"gift.approve", "gift.reject"}, On: map[string]string{"approved": "close", "rejected": "close"}}}
	flow := &tasktype.TaskType{Key: "vip_gift_request", Nodes: []tasktype.Node{{ID: "coe", Actions: []string{"transfer", "close"}, Plugins: review}}}
	if is := s.Issues(flow); len(is) != 1 || is[0].Path != "nodes.0.actions" || !strings.Contains(is[0].Message, "close") {
		t.Fatalf("flow type issues: %v", is)
	}
	flow.Nodes[0].Actions = []string{"transfer"}
	if is := s.Issues(flow); len(is) != 0 {
		t.Fatalf("valid flow type: %v", is)
	}
	// 同样的节点放在别的任务类型里不受限制
	other := &tasktype.TaskType{Key: "other", Nodes: []tasktype.Node{{ID: "n", Actions: []string{"close"}, Plugins: review}}}
	if is := s.Issues(other); len(is) != 0 {
		t.Fatalf("other type: %v", is)
	}

	bind := map[string]tasktype.Binding{"user_ids": {From: tasktype.BindField, Value: "uid"}}
	submit := tasktype.NodePlugin{Plugin: "gift", Actions: []string{"gift.submit"}, Bind: bind, On: map[string]string{"submitted": "stay", "succeeded": "close", "partial": "stay"}}
	if is := s.pluginIssues(submit, ""); len(is) != 0 {
		t.Fatalf("phase outcomes on the submitting node: %v", is)
	}
	// 只审批、不发起的节点没有单据结果
	if is := s.pluginIssues(tasktype.NodePlugin{Plugin: "gift", Actions: []string{"gift.approve"}, On: map[string]string{"succeeded": "close"}}, ""); len(is) != 1 {
		t.Fatalf("phase outcome without submit: %v", is)
	}
}

// 同一任务里审批时，驳回必须退回发起节点。
func TestInlineReviewMustGoBack(t *testing.T) {
	s, err := New(nil, nil, nil, nil, nil, Plugin{Manifest: giftManifest(t), Requester: stubRequester{}, Reader: stubReader{}})
	if err != nil {
		t.Fatal(err)
	}
	bind := map[string]tasktype.Binding{"user_ids": {From: tasktype.BindField, Value: "uid"}}
	def := func(rejected string) *tasktype.TaskType {
		return &tasktype.TaskType{Key: "reminder", Nodes: []tasktype.Node{
			{ID: "rm", Name: "RM 申请", Actions: []string{"close"}, Plugins: []tasktype.NodePlugin{{Plugin: "gift", Actions: []string{"gift.submit"}, Bind: bind, On: map[string]string{"submitted": "next"}}}},
			{ID: "coe", Name: "COE 审批", Actions: []string{"transfer"}, Plugins: []tasktype.NodePlugin{{Plugin: "gift", Actions: []string{"gift.approve", "gift.reject"}, On: map[string]string{"approved": "close", "rejected": rejected}}}},
		}}
	}
	if is := s.Issues(def("back")); len(is) != 0 {
		t.Fatalf("valid: %v", is)
	}
	if is := s.Issues(def("close")); len(is) != 1 || is[0].Path != "nodes.1.plugins" || !strings.Contains(is[0].Message, "RM 申请") {
		t.Fatalf("rejected: close: %v", is)
	}
}

// 申请单只有一级审批：第一次通过就执行，所以不能把后面的节点也配成审批。已发布的旧配置在运行时同样被拒绝。
func TestOneReviewLevelOnly(t *testing.T) {
	s, err := New(nil, nil, nil, nil, nil, Plugin{Manifest: giftManifest(t), Requester: stubRequester{}, Reader: stubReader{}})
	if err != nil {
		t.Fatal(err)
	}
	review := func(approved string) []tasktype.NodePlugin {
		return []tasktype.NodePlugin{{Plugin: "gift", Actions: []string{"gift.approve", "gift.reject"}, On: map[string]string{"approved": approved, "rejected": "close"}}}
	}
	def := &tasktype.TaskType{Key: "vip_gift_request", Nodes: []tasktype.Node{
		{ID: "a", Name: "一级", Plugins: review("next")}, {ID: "m", Name: "登记"}, {ID: "b", Name: "二级", Plugins: review("close")}}}
	if is := s.Issues(def); len(is) != 1 || is[0].Path != "nodes.0.plugins.0.on" || !strings.Contains(is[0].Message, "二级") {
		t.Fatalf("two levels: %v", is)
	}
	// 运行时：任务停在一级节点上，由有资格的人处理
	o := &model.PluginObject{PluginKey: "gift", Status: StatusPendingReview, OwnerId: "rm", Data: `{}`}
	flow := &source{def: def, node: def.Nodes[0], task: &task.Task{NodeID: "a", AssigneeID: "coe", Status: task.TaskStatusPending}}
	s.Authz = directory.StaticPermissions{"coe": {"plugin.gift.review"}}
	can := func(key string) error {
		a, _ := s.Manifest("gift").Action(key)
		return s.allowed(context.Background(), rules[a.Handler], a, o, flow, nil, Caller{User: "coe"})
	}
	if err := can("gift.approve"); !errors.Is(err, task.ErrState) {
		t.Fatalf("approve on the first of two levels: %v", err)
	}
	if err := can("gift.reject"); err != nil { // 仍可以驳回，不会卡住
		t.Fatalf("reject: %v", err)
	}
	// 升级给上级、由上级审批仍是一级审批；通过后进入不审批的节点也可以
	def.Nodes[0].Plugins = review("close")
	flow.node = def.Nodes[0]
	if is := s.Issues(def); len(is) != 0 {
		t.Fatalf("one level: %v", is)
	}
	if err := can("gift.approve"); err != nil {
		t.Fatal(err)
	}
	// 没有接入权限校验时，声明了权限的动作一律拒绝
	s.Authz = nil
	if err := can("gift.approve"); err == nil {
		t.Fatal("approved without an authorizer")
	}
}
