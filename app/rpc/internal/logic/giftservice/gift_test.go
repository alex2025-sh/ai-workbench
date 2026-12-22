package giftservicelogic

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

	taskservicelogic "github.com/alex2025-sh/ai-workbench/app/rpc/internal/logic/taskservice"
	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/rpctest"
	"github.com/alex2025-sh/ai-workbench/app/rpc/pb"
	"github.com/alex2025-sh/ai-workbench/internal/source"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
)

const (
	alice = "rm.alice@example.com"
	bob   = "rm.bob@example.com"
	frank = "coe.frank@example.com"
	grace = "coe.grace@example.com"
	ops   = "ops@example.com"
)

type env struct {
	*rpctest.Env
	t   *testing.T
	src *pb.TaskSummary // 信号任务，在 alice 名下
}

func newEnv(t *testing.T) *env {
	e := &env{Env: rpctest.New(t), t: t}
	e.ok(e.push("vip_moment", "M1", source.OpUpsert, `{"uid":"10000001","site_id":"BYBIT","moment":"birthday"}`))
	e.src = e.find(alice, "vip_moment")
	return e
}

func (e *env) ok(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) code(err error, want codes.Code) {
	e.t.Helper()
	if status.Code(err) != want {
		e.t.Fatalf("got %v, want %s", err, want)
	}
}

func (e *env) push(typ, key, op, fields string) error {
	_, err := e.Sources.Push(rpctest.As(ops), source.Envelope{TaskType: typ, Key: key, Op: op, OccurredAt: e.Now().UnixMilli(), Fields: []byte(fields)})
	return err
}

func (e *env) find(user, typ string) *pb.TaskSummary {
	e.t.Helper()
	r, err := taskservicelogic.NewListTasksLogic(rpctest.As(user), e.Svc).ListTasks(&pb.ListTasksReq{TaskType: typ})
	e.ok(err)
	if len(r.Items) != 1 {
		e.t.Fatalf("%s has %d %s tasks", user, len(r.Items), typ)
	}
	return r.Items[0]
}

func (e *env) detail(user string, id int64) *pb.TaskDetail {
	e.t.Helper()
	d, err := taskservicelogic.NewGetTaskLogic(rpctest.As(user), e.Svc).GetTask(&pb.TaskIdReq{Id: id})
	e.ok(err)
	return d
}

func (e *env) fields(over map[string]string) []byte {
	m := map[string]string{"gift_set": "生日礼盒 A", "distribution_date": fmt.Sprint(e.Now().Add(time.Hour).UnixMilli()), "remark": "客户下周生日"}
	for k, v := range over {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return b
}

func (e *env) submit(user string, id int64, fields []byte, byAI bool) (*pb.TaskSummary, error) {
	return NewSubmitGiftLogic(rpctest.As(user), e.Svc).SubmitGift(&pb.SubmitGiftReq{TaskId: id, FieldsJson: fields, ByAi: byAI})
}

func (e *env) review(user string, t *pb.TaskSummary, approve bool, note string) (*pb.TaskSummary, error) {
	return NewReviewGiftLogic(rpctest.As(user), e.Svc).ReviewGift(&pb.ReviewGiftReq{TaskId: t.Id, Approve: approve, Note: note, ExpectVersion: t.Version})
}

func (e *env) must(t *pb.TaskSummary, err error) *pb.TaskSummary {
	e.t.Helper()
	e.ok(err)
	return t
}

func (e *env) act(user string, id int64, action string) error {
	_, err := taskservicelogic.NewActTaskLogic(rpctest.As(user), e.Svc).ActTask(&pb.ActTaskReq{Id: id, Action: action})
	return err
}

func (e *env) transfer(user string, id int64, to string) error {
	_, err := taskservicelogic.NewTransferTaskLogic(rpctest.As(user), e.Svc).TransferTask(&pb.TransferTaskReq{Id: id, AssigneeId: to, Reason: "换人"})
	return err
}

func (e *env) launch(s *pb.TaskSummary) (*pb.ActionOption, map[string]any) {
	e.t.Helper()
	for _, a := range s.Actions {
		if a.Key == "plugin" {
			var m map[string]any
			e.ok(json.Unmarshal(a.LaunchJson, &m))
			return a, m
		}
	}
	return nil, nil
}

// approved 走到 COE 通过，返回通过后的详情（COE 视角）。
func (e *env) approved(set string) *pb.TaskDetail {
	e.t.Helper()
	v := e.must(e.submit(alice, e.src.Id, e.fields(map[string]string{"gift_set": set}), false))
	if calls, _ := e.VipOps.Stats(); calls != 0 {
		e.t.Fatal("called before the approval")
	}
	v = e.must(e.review(v.AssigneeId, v, true, ""))
	if v.Status != pb.TaskStatus_TASK_STATUS_SOLVED || v.Resolution != "approved" {
		e.t.Fatalf("approved = %v", v)
	}
	return e.detail(v.AssigneeId, v.Id)
}

func (e *env) failures(user string) int {
	n := 0
	for _, s := range e.Lark.Sent() {
		if s.Target == user && slices.ContainsFunc(s.Card.Fields, func(f tasktype.KV) bool { return f.Label == "VipOps 建单" }) {
			n++
		}
	}
	return n
}

// 主流程：信号任务 → 提交 → 驳回 → 修改重提 → 通过 → 建单。
func TestGiftFlow(t *testing.T) {
	e := newEnv(t)

	// 按钮的结构是与前端的约定
	b, m := e.launch(e.src)
	raw, _ := json.Marshal(m)
	if want := `{"eventPolicies":{"submitted":{"contextType":"gift_create_context","mode":"send"}},"input":{"distribute_logic":"birthday","mode":"create","site_id":"BYBIT","uid":"10000001"},"pluginKey":"gift.application","requiresAiTarget":false}`; b.Label != "申请礼物" || string(raw) != want {
		t.Fatalf("launch = %s %s", b.Label, raw)
	}

	for _, bad := range []map[string]string{{"gift_set": " "}, {"distribute_logic": "other"}, {"distribution_date": "明天"}, {"nope": "1"}} {
		_, err := e.submit(alice, e.src.Id, e.fields(bad), false)
		e.code(err, codes.InvalidArgument)
	}
	_, err := e.submit(bob, e.src.Id, e.fields(nil), false)
	e.code(err, codes.PermissionDenied)

	v := e.must(e.submit(alice, e.src.Id, e.fields(nil), false))
	coe := v.AssigneeId
	if v.TaskTypeKey != "vip_gift" || v.NodeId != "coe" || (coe != frank && coe != grace) {
		t.Fatalf("submitted = %v", v)
	}

	// 两边互相可见；COE 打不开信号任务，但知道申请从哪来
	s := e.detail(alice, e.src.Id)
	if b, _ = e.launch(s.Task); len(s.Linked) != 1 || s.Linked[0].Id != v.Id || s.Linked[0].Origin || !s.Linked[0].CanOpen || b.DisabledReason == "" {
		t.Fatalf("signal = %v", s)
	}
	d := e.detail(coe, v.Id)
	if len(d.Linked) != 1 || !d.Linked[0].Origin || d.Linked[0].CanOpen || d.Linked[0].Title != "VIP 10000001 生日" {
		t.Fatalf("links = %v", d.Linked)
	}
	if _, m = e.launch(d.Task); m["input"].(map[string]any)["mode"] != "approve" || m["input"].(map[string]any)["gift_set"] != "生日礼盒 A" || len(d.Task.Actions) != 1 || d.Task.CanStart || !d.Task.CanTransfer {
		t.Fatalf("coe actions = %v", d.Task)
	}

	// 提交后 RM 不能关闭，也不能审批；驳回必须写原因；审批必须带看到的版本
	if e.act(alice, v.Id, "close") == nil || e.act(coe, v.Id, "close") == nil {
		t.Fatal("cannot be closed under review")
	}
	_, err = e.review(alice, v, true, "")
	e.code(err, codes.PermissionDenied)
	_, err = e.review(coe, v, false, " ")
	e.code(err, codes.InvalidArgument)
	_, err = e.review(coe, &pb.TaskSummary{Id: v.Id}, true, "")
	e.code(err, codes.InvalidArgument)

	stale := v
	v = e.must(e.review(coe, v, false, "换个套组"))
	if v.NodeId != "rm" || v.AssigneeId != alice {
		t.Fatalf("rejected = %v", v)
	}
	if _, m = e.launch(e.find(alice, "vip_gift")); m["input"].(map[string]any)["mode"] != "review" || m["input"].(map[string]any)["reject_note"] != "换个套组" {
		t.Fatalf("rm launch = %v", m)
	}

	// 所有字段都可以改，没传的保持原值；COE 用旧页面审批会被拒绝
	v = e.must(e.submit(alice, v.Id, []byte(`{"gift_set":"生日礼盒 B","uid":"10000002"}`), false))
	_, err = e.review(v.AssigneeId, stale, true, "")
	e.code(err, codes.Aborted)
	v = e.must(e.review(v.AssigneeId, v, true, "同意"))
	d = e.detail(alice, v.Id)
	if d.Fields[0].Value != "10000002" || d.Fields[3].Value != "生日礼盒 B" || d.Fields[5].Value != "客户下周生日" {
		t.Fatalf("fields = %v", d.Fields)
	}
	if d.Task.Resolution != "approved" || d.Job.GetStatus() != "succeeded" || d.Job.Id != "JOB-0001" {
		t.Fatalf("job = %v", d.Job)
	}
	var kinds []string
	for _, h := range d.History {
		kinds = append(kinds, h.Kind)
	}
	if want := []string{"created", "submit", "reject", "submit", "approve", "job_done"}; !slices.Equal(kinds, want) {
		t.Fatalf("history = %v", kinds)
	}

	// 信号任务不受影响：显示建单结果，可以再次申请，由 RM 自己关闭
	s = e.detail(alice, e.src.Id)
	if b, _ = e.launch(s.Task); s.Task.Status != pb.TaskStatus_TASK_STATUS_PENDING || b.DisabledReason != "" || s.Linked[0].Job.GetId() != "JOB-0001" {
		t.Fatalf("signal after approval = %v", s)
	}
	e.ok(e.act(alice, e.src.Id, "close"))
}

// AI 创建：留下任务记录，停在 RM；RM 补齐后提交，或者关闭。
func TestGiftByAI(t *testing.T) {
	e := newEnv(t)
	v := e.must(e.submit(alice, e.src.Id, []byte(`{"gift_set":"生日礼盒 A"}`), true))
	if v.NodeId != "rm" || v.AssigneeId != alice || !v.ByAi {
		t.Fatalf("ai draft = %v", v)
	}
	_, err := e.submit(alice, v.Id, e.fields(nil), true) // AI 不能替 RM 提交
	e.code(err, codes.FailedPrecondition)
	_, err = e.submit(alice, v.Id, nil, false) // 没填全
	e.code(err, codes.InvalidArgument)
	if a := v.Actions[len(v.Actions)-1]; a.Key != "close" || a.Label != "关闭" {
		t.Fatalf("close option = %v", a)
	}
	e.ok(e.act(alice, v.Id, "close"))
	if r := e.detail(alice, v.Id).Task.Resolution; r != "closed" {
		t.Fatalf("resolution = %s", r)
	}

	v = e.must(e.submit(alice, e.src.Id, nil, true)) // 关闭后可以重新创建
	if v = e.must(e.submit(alice, v.Id, e.fields(nil), false)); v.NodeId != "coe" {
		t.Fatalf("submitted = %v", v)
	}
}

// 推送创建：停在 RM；不接受 close，重复推送不覆盖 RM 填的内容。
func TestGiftPushed(t *testing.T) {
	e := newEnv(t)
	e.ok(e.push("vip_gift", "K1", source.OpUpsert, `{"uid":"10000003","site_id":"EU","distribute_logic":"upgrade"}`))
	v := e.must(e.submit(bob, e.find(bob, "vip_gift").Id, e.fields(nil), false))
	if e.push("vip_gift", "K1", source.OpClose, "") == nil {
		t.Fatal("close should be refused")
	}
	e.ok(e.push("vip_gift", "K1", source.OpUpsert, `{"uid":"10000004"}`))
	if d := e.detail(bob, v.Id); d.Task.NodeId != "coe" || d.Fields[0].Value != "10000003" {
		t.Fatalf("overwritten by a push: %v", d.Fields)
	}
}

// 信号消失只关信号任务，进行中的礼物申请照常走完。
func TestSignalGone(t *testing.T) {
	e := newEnv(t)
	v := e.must(e.submit(alice, e.src.Id, e.fields(nil), false))
	e.ok(e.push("vip_moment", "M1", source.OpClose, ""))
	if s := e.detail(alice, e.src.Id); s.Task.Resolution != "auto_closed" {
		t.Fatalf("signal = %v", s.Task)
	}
	if v = e.must(e.review(v.AssigneeId, v, true, "")); v.Resolution != "approved" {
		t.Fatalf("gift = %v", v)
	}
}

// 提交过的人不能审批：分配时排除，转交（含 task.admin）时拒绝。
func TestGiftSelfApproval(t *testing.T) {
	e := newEnv(t)
	v := e.must(e.submit(alice, e.src.Id, e.fields(nil), false))
	e.code(e.transfer(v.AssigneeId, v.Id, alice), codes.PermissionDenied)
	e.code(e.transfer(ops, v.Id, alice), codes.PermissionDenied)
	e.must(e.review(v.AssigneeId, v, true, ""))
	e.ok(e.transfer(alice, e.src.Id, frank))
	for range 5 {
		if v = e.must(e.submit(frank, e.src.Id, e.fields(nil), false)); v.AssigneeId != grace {
			t.Fatalf("assigned to the submitter: %s", v.AssigneeId)
		}
		e.must(e.review(grace, v, true, ""))
	}
}

// 连点、多个标签页同时提交：只创建一个申请。
func TestGiftSubmitOnce(t *testing.T) {
	e := newEnv(t)
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() { defer wg.Done(); _, errs[i] = e.submit(alice, e.src.Id, e.fields(nil), false) }()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		} else {
			e.code(err, codes.FailedPrecondition)
		}
	}
	if n := len(e.detail(alice, e.src.Id).Linked); ok != 1 || n != 1 {
		t.Fatalf("created %d, linked %d", ok, n)
	}
}

// 超时但其实建成了：同一个幂等键重试，只建一单。
func TestGiftJobTimeout(t *testing.T) {
	e := newEnv(t)
	d := e.approved("超时礼盒")
	if d.Job.Status != "pending" || e.failures(alice) != 0 {
		t.Fatalf("a timeout is not a failure: %v", d.Job)
	}
	e.Advance(61 * time.Second)
	e.ok(e.Ticker.Tick(rpctest.As("")))
	if calls, jobs := e.VipOps.Stats(); e.detail(alice, d.Task.Id).Job.Status != "succeeded" || calls != 2 || jobs != 1 {
		t.Fatalf("calls %d jobs %d", calls, jobs)
	}
}

// 明确拒绝：不重试，通知 RM 与 COE；RM 从信号任务重新申请。
func TestGiftJobRefused(t *testing.T) {
	e := newEnv(t)
	d := e.approved("拒绝礼盒")
	if j := d.Job; j.Status != "failed" || j.Uncertain || !strings.Contains(j.Error, "不能用于站点") || d.Task.Resolution != "approved" {
		t.Fatalf("job = %v", j)
	}
	e.Advance(24 * time.Hour)
	_ = e.Ticker.Tick(rpctest.As(""))
	if calls, _ := e.VipOps.Stats(); calls != 1 || e.failures(alice) != 1 || e.failures(d.Task.AssigneeId) != 1 {
		t.Fatalf("calls %d, notified %d %d", calls, e.failures(alice), e.failures(d.Task.AssigneeId))
	}
	v := e.must(e.submit(alice, e.src.Id, e.fields(nil), false))
	e.must(e.review(v.AssigneeId, v, true, ""))
	if j := e.detail(alice, v.Id).Job; j.Status != "succeeded" {
		t.Fatalf("second request = %v", j)
	}
}

// 对方一直不可用：审批不受影响；10 次后标为未确认并通知一次。
func TestGiftJobDown(t *testing.T) {
	e := newEnv(t)
	e.VipOps.SetDown(true)
	d := e.approved("生日礼盒 A")
	for range 12 {
		e.Advance(6*time.Hour + time.Minute)
		_ = e.Ticker.Tick(rpctest.As("")) // 对方故障时返回错误，属于预期
	}
	j := e.detail(alice, d.Task.Id).Job
	if calls, _ := e.VipOps.Stats(); j.Status != "failed" || !j.Uncertain || calls != 10 || e.failures(alice) != 1 {
		t.Fatalf("job = %v, calls %d, notified %d", j, calls, e.failures(alice))
	}
}
