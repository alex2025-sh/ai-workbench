package taskservicelogic

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/rpctest"
	"github.com/alex2025-sh/ai-workbench/app/rpc/pb"
	"github.com/alex2025-sh/ai-workbench/internal/source"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
)

const (
	bob   = "rm.bob@example.com"
	frank = "coe.frank@example.com"
	grace = "coe.grace@example.com"
	ops   = "ops@example.com"
)

type gift struct {
	t   *testing.T
	env *rpctest.Env
	src *pb.TaskSummary // 来源任务「VIP 礼物时机」，在 alice 名下
}

func newGift(t *testing.T) *gift {
	g := &gift{t: t, env: rpctest.New(t)}
	g.push("vip_moment", "M1", `{"uid":"10000001","site_id":"BYBIT","moment":"birthday"}`)
	g.src = g.find(alice, "vip_moment")
	return g
}

func (g *gift) push(typ, key, fields string) {
	g.t.Helper()
	if _, err := g.env.Sources.Push(rpctest.As(ops), source.Envelope{TaskType: typ, Key: key, Op: source.OpUpsert, OccurredAt: g.env.Now().UnixMilli(), Fields: []byte(fields)}); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gift) find(user, typ string) *pb.TaskSummary {
	g.t.Helper()
	for _, it := range list(g.t, g.env, user, "").Items {
		if it.TaskTypeKey == typ && it.Status != pb.TaskStatus_TASK_STATUS_SOLVED {
			return it
		}
	}
	return nil
}

func (g *gift) detail(user string, id int64) *pb.TaskDetail {
	g.t.Helper()
	d, err := NewGetTaskLogic(rpctest.As(user), g.env.Svc).GetTask(&pb.TaskIdReq{Id: id})
	if err != nil {
		g.t.Fatal(err)
	}
	return d
}

func (g *gift) fields(over map[string]string) []byte {
	m := map[string]string{"gift_set": "生日礼盒 A", "distribution_date": fmt.Sprint(g.env.Now().Add(time.Hour).UnixMilli()), "remark": "客户下周生日"}
	for k, v := range over {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return b
}

func (g *gift) create(user string, req *pb.CreateLinkedTaskReq) (*pb.TaskSummary, error) {
	return NewCreateLinkedTaskLogic(rpctest.As(user), g.env.Svc).CreateLinkedTask(req)
}

func (g *gift) act(user string, t *pb.TaskSummary, action string, fields []byte, note string) (*pb.TaskSummary, error) {
	return NewActTaskLogic(rpctest.As(user), g.env.Svc).ActTask(&pb.ActTaskReq{Id: t.Id, Action: action, ExpectNode: t.NodeId, ExpectVersion: t.Version, FieldsJson: fields, Note: note})
}

func (g *gift) must(t *pb.TaskSummary, err error) *pb.TaskSummary {
	g.t.Helper()
	if err != nil {
		g.t.Fatal(err)
	}
	return t
}

func (g *gift) transfer(user string, id int64, to string) error {
	_, err := NewTransferTaskLogic(rpctest.As(user), g.env.Svc).TransferTask(&pb.TransferTaskReq{Id: id, AssigneeId: to, Reason: "换人"})
	return err
}

func wantCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if status.Code(err) != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}

func launchOf(t *testing.T, s *pb.TaskSummary) (string, map[string]any) {
	t.Helper()
	for _, a := range s.Actions {
		if a.Key == "plugin" {
			var m map[string]any
			if err := json.Unmarshal(a.LaunchJson, &m); err != nil {
				t.Fatal(err)
			}
			return a.Label, m
		}
	}
	return "", nil
}

// 主流程：来源任务申请礼物 → 直接到 COE → 驳回 → RM 修改重提 → COE 通过，任务结束。
func TestGiftFlow(t *testing.T) {
	g := newGift(t)

	// 按钮带着交给前端插件的结构，占位已替换
	label, launch := launchOf(t, g.src)
	raw, _ := json.Marshal(launch)
	if want := `{"eventPolicies":{"submitted":{"contextType":"gift_create_context","mode":"send"}},"input":{"mode":"create","uid":"10000001"},"pluginKey":"gift.application","requiresAiTarget":false}`; label != "申请礼物" || string(raw) != want {
		t.Fatalf("launch = %s %s", label, raw)
	}
	f, err := NewGetTaskFormLogic(rpctest.As(alice), g.env.Svc).GetTaskForm(&pb.TaskIdReq{Id: g.src.Id})
	if err != nil || f.Title != "VIP 礼物申请" || !slices.Equal(f.Actions, []string{"create_task"}) || f.Fields[0].Value != "10000001" || f.Fields[1].Value != "birthday" || f.NextAssignee != "COE 审批" {
		t.Fatalf("form = %v %v", f, err)
	}

	// 缺必填、取值不对、未知字段：说明原因，什么都不创建
	for _, bad := range []map[string]string{{"gift_set": " "}, {"distribute_logic": "other"}, {"distribution_date": "明天"}, {"nope": "1"}} {
		_, err := g.create(alice, &pb.CreateLinkedTaskReq{Id: g.src.Id, FieldsJson: g.fields(bad)})
		wantCode(t, err, codes.InvalidArgument)
	}
	_, err = g.create(bob, &pb.CreateLinkedTaskReq{Id: g.src.Id, FieldsJson: g.fields(nil)})
	wantCode(t, err, codes.PermissionDenied)

	v := g.must(g.create(alice, &pb.CreateLinkedTaskReq{Id: g.src.Id, FieldsJson: g.fields(nil)}))
	if v.TaskTypeKey != "vip_gift" || v.NodeId != "coe" || (v.AssigneeId != frank && v.AssigneeId != grace) || v.ByAi {
		t.Fatalf("created = %v", v)
	}
	coe := v.AssigneeId

	// 两边互相能看到；COE 打不开来源任务，但知道申请从哪来
	s := g.detail(alice, g.src.Id)
	if len(s.Linked) != 1 || s.Linked[0].Id != v.Id || s.Linked[0].Rel != "created" || !s.Linked[0].CanOpen {
		t.Fatalf("origin links = %v", s.Linked)
	}
	if s.Task.Actions[0].DisabledReason == "" {
		t.Fatal("申请进行中时不能再次发起")
	}
	d := g.detail(coe, v.Id)
	if len(d.Linked) != 1 || d.Linked[0].Id != g.src.Id || d.Linked[0].Rel != "origin" || d.Linked[0].CanOpen || d.Linked[0].Title != "VIP 10000001 生日" {
		t.Fatalf("gift links = %v", d.Linked)
	}
	if h := d.History; len(h) != 2 || h[0].Kind != "created" || h[1].Kind != "submit" || h[1].Actor != alice {
		t.Fatalf("history = %v", h)
	}
	if label, launch = launchOf(t, d.Task); label != "审批" || launch["input"].(map[string]any)["mode"] != "approve" || len(d.Task.Actions) != 1 || d.Task.CanStart || !d.Task.CanTransfer {
		t.Fatalf("coe actions = %v", d.Task)
	}

	// 只有当前处理人能审批；驳回必须写原因；审批必须带看到的版本
	_, err = g.act(alice, v, "approve", nil, "")
	wantCode(t, err, codes.PermissionDenied)
	_, err = g.act(coe, v, "reject", nil, " ")
	wantCode(t, err, codes.InvalidArgument)
	_, err = NewActTaskLogic(rpctest.As(coe), g.env.Svc).ActTask(&pb.ActTaskReq{Id: v.Id, Action: "approve"})
	wantCode(t, err, codes.InvalidArgument)

	// 驳回：回到提交人，表单里带着原因
	stale := v
	v = g.must(g.act(coe, v, "reject", nil, "换个套组"))
	if v.NodeId != "rm" || v.AssigneeId != alice || v.Status != pb.TaskStatus_TASK_STATUS_PENDING {
		t.Fatalf("rejected = %v", v)
	}
	if f, err = NewGetTaskFormLogic(rpctest.As(alice), g.env.Svc).GetTaskForm(&pb.TaskIdReq{Id: v.Id}); err != nil || f.Note != "换个套组" || !slices.Equal(f.Actions, []string{"submit"}) {
		t.Fatalf("form after reject = %v %v", f, err)
	}
	mine := g.find(alice, "vip_gift")
	if label, launch = launchOf(t, mine); label != "核对并提交" || launch["input"].(map[string]any)["mode"] != "review" {
		t.Fatalf("rm launch = %v", launch)
	}

	// 只传改动的字段，其余保持原值，UID 也可以改；COE 用旧页面审批会被拒绝
	v = g.must(g.act(alice, mine, "submit", []byte(`{"gift_set":"生日礼盒 B","uid":"10000002"}`), ""))
	_, err = g.act(v.AssigneeId, stale, "approve", nil, "")
	wantCode(t, err, codes.Aborted)
	v = g.must(g.act(v.AssigneeId, v, "approve", nil, "同意"))
	if v.Status != pb.TaskStatus_TASK_STATUS_SOLVED || v.Resolution != "approved" {
		t.Fatalf("approved = %v", v)
	}
	d = g.detail(alice, v.Id)
	if d.Fields[0].Value != "10000002" || d.Fields[3].Value != "生日礼盒 B" || d.Fields[5].Value != "客户下周生日" {
		t.Fatalf("fields = %v", d.Fields)
	}

	// 审批结果不影响来源任务：仍由 RM 自己处理，之后还能再申请
	s = g.detail(alice, g.src.Id)
	if s.Task.Status != pb.TaskStatus_TASK_STATUS_PENDING || s.Task.Actions[0].DisabledReason != "" || s.Linked[0].Resolution != "approved" {
		t.Fatalf("origin after approval = %v", s)
	}
	g.must(g.act(alice, s.Task, "close", nil, ""))
}

// AI 代建：留下任务记录，停在 RM 节点；RM 核对、补齐后提交，或者关闭。
func TestGiftByAI(t *testing.T) {
	g := newGift(t)
	v := g.must(g.create(alice, &pb.CreateLinkedTaskReq{Id: g.src.Id, FieldsJson: []byte(`{"gift_set":"生日礼盒 A"}`), ByAi: true}))
	if v.NodeId != "rm" || v.AssigneeId != alice || !v.ByAi {
		t.Fatalf("ai draft = %v", v)
	}
	if h := g.detail(alice, v.Id).History; len(h) != 1 || !strings.Contains(string(h[0].DetailJson), `"by_ai": true`) {
		t.Fatalf("history = %v", h)
	}
	_, err := g.act(alice, v, "submit", nil, "") // AI 没填全
	wantCode(t, err, codes.InvalidArgument)
	// 不申请了：RM 关闭，必须写原因
	if a := v.Actions[len(v.Actions)-1]; a.Key != "close" || a.Label != "关闭" || !a.NoteRequired {
		t.Fatalf("close option = %v", a)
	}
	if _, err := g.act(alice, v, "close", nil, " "); err == nil {
		t.Fatal("closing needs a reason")
	}
	v = g.must(g.act(alice, v, "close", nil, "客户已离开"))
	if v.Resolution != "closed" || g.detail(alice, v.Id).Callout != nil {
		t.Fatalf("closed = %v", v)
	}
	// 关闭后可以重新发起
	v = g.must(g.create(alice, &pb.CreateLinkedTaskReq{Id: g.src.Id, ByAi: true}))
	if v = g.must(g.act(alice, v, "submit", g.fields(nil), "")); v.NodeId != "coe" {
		t.Fatalf("submitted = %v", v)
	}
}

// 推送创建：按客户找到 RM，等 RM 提交；不接受 close，重复推送不会覆盖 RM 填的内容。
func TestGiftPushed(t *testing.T) {
	g := newGift(t)
	g.push("vip_gift", "K1", `{"uid":"10000003","site_id":"EU","distribute_logic":"upgrade"}`)
	v := g.find(bob, "vip_gift")
	if v == nil || v.NodeId != "rm" {
		t.Fatalf("pushed = %v", v)
	}
	_, err := g.env.Sources.Push(rpctest.As(ops), source.Envelope{TaskType: "vip_gift", Key: "K1", Op: source.OpClose, OccurredAt: g.env.Now().UnixMilli()})
	if err == nil {
		t.Fatal("close should be refused")
	}
	v = g.must(g.act(bob, v, "submit", g.fields(nil), ""))
	g.push("vip_gift", "K1", `{"uid":"10000004","site_id":"EU"}`)
	if d := g.detail(bob, v.Id); d.Fields[0].Value != "10000003" || d.Fields[3].Value != "生日礼盒 A" {
		t.Fatalf("overwritten by a push: %v", d.Fields)
	}
	// 内置动作只有转交
	for _, a := range []string{"close", "no_response", "snooze", "escalate"} {
		if _, err := g.act(v.AssigneeId, v, a, nil, ""); err == nil {
			t.Fatalf("%s should not be allowed", a)
		}
	}
	if _, err := NewStartProcessingLogic(rpctest.As(v.AssigneeId), g.env.Svc).StartProcessing(&pb.TaskIdReq{Id: v.Id}); err == nil {
		t.Fatal("start should not be allowed")
	}
}

// 提交过申请的人不能审批它，转交也不行，task.admin 转交同样受限。
func TestGiftSelfApproval(t *testing.T) {
	g := newGift(t)
	v := g.must(g.create(alice, &pb.CreateLinkedTaskReq{Id: g.src.Id, FieldsJson: g.fields(nil)}))
	wantCode(t, g.transfer(v.AssigneeId, v.Id, alice), codes.PermissionDenied)
	wantCode(t, g.transfer(ops, v.Id, alice), codes.PermissionDenied)
	// frank 作为提交人时，随机分配只会给 grace
	if err := g.transfer(alice, g.src.Id, frank); err != nil {
		t.Fatal(err)
	}
	v = g.must(g.act(v.AssigneeId, g.detail(v.AssigneeId, v.Id).Task, "approve", nil, ""))
	for range 5 {
		v = g.must(g.create(frank, &pb.CreateLinkedTaskReq{Id: g.src.Id, FieldsJson: g.fields(nil)}))
		if v.AssigneeId != grace {
			t.Fatalf("assigned to the submitter: %v", v.AssigneeId)
		}
		g.must(g.act(grace, v, "approve", nil, ""))
	}
}

// 连点、多个标签页同时提交：只创建一个申请。
func TestGiftCreateOnce(t *testing.T) {
	g := newGift(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := g.create(alice, &pb.CreateLinkedTaskReq{Id: g.src.Id, FieldsJson: g.fields(nil)})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				ok++
			} else if c := status.Code(err); c != codes.FailedPrecondition {
				t.Errorf("unexpected: %v", err)
			}
		}()
	}
	wg.Wait()
	if n := len(g.detail(alice, g.src.Id).Linked); ok != 1 || n != 1 {
		t.Fatalf("created %d, linked %d", ok, n)
	}
}

// approved 走到 COE 通过，返回通过后的详情（COE 视角）。
func (g *gift) approved(set string) *pb.TaskDetail {
	g.t.Helper()
	v := g.must(g.create(alice, &pb.CreateLinkedTaskReq{Id: g.src.Id, FieldsJson: g.fields(map[string]string{"gift_set": set})}))
	if calls, _ := g.env.VipOps.Stats(); calls != 0 {
		g.t.Fatal("called before the approval")
	}
	coe := v.AssigneeId
	v = g.must(g.act(coe, v, "approve", nil, ""))
	if v.Status != pb.TaskStatus_TASK_STATUS_SOLVED || v.Resolution != "approved" {
		g.t.Fatalf("approved = %v", v)
	}
	return g.detail(coe, v.Id)
}

func (g *gift) retry(user string, id int64) error {
	_, err := NewRetryCalloutLogic(rpctest.As(user), g.env.Svc).RetryCallout(&pb.TaskIdReq{Id: id})
	return err
}

func (g *gift) tick(d time.Duration) {
	g.t.Helper()
	g.env.Advance(d)
	_ = g.env.Ticker.Tick(rpctest.As("")) // 对方故障时 Tick 会返回错误，属于预期
}

// failures 返回某人收到的建单失败通知数。
func (g *gift) failures(user string) int {
	n := 0
	for _, s := range g.env.Lark.Sent() {
		if s.Target == user && slices.ContainsFunc(s.Card.Fields, func(f tasktype.KV) bool { return f.Label == "建单结果" }) {
			n++
		}
	}
	return n
}

// 通过后自动建单，单号记在任务上。
func TestGiftCallout(t *testing.T) {
	g := newGift(t)
	d := g.approved("生日礼盒 A")
	if c := d.Callout; c.GetStatus() != "succeeded" || c.ExternalId != "JOB-0001" || c.Label != "VipOps 建单" || c.CanRetry {
		t.Fatalf("callout = %v", c)
	}
	if h := d.History[len(d.History)-1]; h.Kind != "callout_done" || h.Actor != "system" {
		t.Fatalf("history = %v", h)
	}
	wantCode(t, g.retry(d.Task.AssigneeId, d.Task.Id), codes.FailedPrecondition) // 成功的不能重试
}

// 超时但其实建成了：用同一个幂等键重试，只建一个。
func TestGiftCalloutTimeout(t *testing.T) {
	g := newGift(t)
	d := g.approved("超时礼盒")
	if d.Callout.Status != "pending" || g.failures(alice) != 0 {
		t.Fatalf("a timeout is not a failure: %v", d.Callout)
	}
	g.tick(61 * time.Second)
	d = g.detail(alice, d.Task.Id)
	if calls, jobs := g.env.VipOps.Stats(); d.Callout.Status != "succeeded" || calls != 2 || jobs != 1 {
		t.Fatalf("callout = %v, calls %d jobs %d", d.Callout, calls, jobs)
	}
}

// 明确拒绝：不自动重试，通知 RM 与 COE，任务保持完结；RM 可以从信号重新申请。
func TestGiftCalloutRefused(t *testing.T) {
	g := newGift(t)
	d := g.approved("拒绝礼盒")
	coe, id := d.Task.AssigneeId, d.Task.Id
	if c := d.Callout; c.Status != "failed" || c.Uncertain || !c.CanRetry || !strings.Contains(c.Error, "不能用于站点") || d.Task.Resolution != "approved" {
		t.Fatalf("callout = %v", c)
	}
	if g.failures(alice) != 1 || g.failures(coe) != 1 {
		t.Fatalf("notified alice %d, coe %d", g.failures(alice), g.failures(coe))
	}
	g.tick(24 * time.Hour)
	if calls, _ := g.env.VipOps.Stats(); calls != 1 {
		t.Fatalf("retried a refusal: %d calls", calls)
	}
	// 只有审批人和 admin 能原样重试
	if g.detail(alice, id).Callout.CanRetry {
		t.Fatal("the applicant cannot retry")
	}
	wantCode(t, g.retry(alice, id), codes.PermissionDenied)
	for _, u := range []string{coe, ops} {
		if err := g.retry(u, id); err != nil {
			t.Fatal(err)
		}
	}
	if calls, jobs := g.env.VipOps.Stats(); calls != 3 || jobs != 0 || g.failures(alice) != 3 {
		t.Fatalf("calls %d jobs %d", calls, jobs)
	}
	v := g.must(g.create(alice, &pb.CreateLinkedTaskReq{Id: g.src.Id, FieldsJson: g.fields(nil)}))
	v = g.must(g.act(v.AssigneeId, v, "approve", nil, ""))
	if c := g.detail(alice, v.Id).Callout; c.Status != "succeeded" {
		t.Fatalf("second request = %v", c)
	}
}

// 对方一直不可用：审批不受影响；重试次数用完后标为结果未知并通知；恢复后审批人重试成功。
func TestGiftCalloutDown(t *testing.T) {
	g := newGift(t)
	g.env.VipOps.SetDown(true)
	d := g.approved("生日礼盒 A")
	id := d.Task.Id
	for range 12 {
		g.tick(6*time.Hour + time.Minute)
	}
	c := g.detail(alice, id).Callout
	if calls, _ := g.env.VipOps.Stats(); c.Status != "failed" || !c.Uncertain || calls != 10 || g.failures(alice) != 1 {
		t.Fatalf("callout = %v, calls %d, notified %d", c, calls, g.failures(alice))
	}
	g.env.VipOps.SetDown(false)
	if err := g.retry(d.Task.AssigneeId, id); err != nil {
		t.Fatal(err)
	}
	if c = g.detail(alice, id).Callout; c.Status != "succeeded" || c.Error != "" {
		t.Fatalf("after recovery = %v", c)
	}
}
