package pluginservicelogic

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	taskservicelogic "github.com/alex2025-sh/ai-workbench/app/rpc/internal/logic/taskservice"
	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/rpctest"
	"github.com/alex2025-sh/ai-workbench/app/rpc/pb"
	"github.com/alex2025-sh/ai-workbench/internal/source"
)

const (
	alice = "rm.alice@example.com"
	bob   = "rm.bob@example.com"
	frank = "coe.frank@example.com"
	grace = "coe.grace@example.com"
)

type flow struct {
	t    *testing.T
	env  *rpctest.Env
	task int64 // 来源任务：VIP 大额净提现，在 alice 名下
	n    int
}

func newFlow(t *testing.T) *flow {
	env := rpctest.New(t)
	if _, err := env.Sources.Push(rpctest.As(alice), source.Envelope{TaskType: "vip_large_withdraw", Key: "W1", Op: source.OpUpsert,
		OccurredAt: env.Now().UnixMilli(), Fields: []byte(`{"uid":"10000001","site_id":"BYBIT","net_withdraw":"52000.10","coin":"USDT"}`)}); err != nil {
		t.Fatal(err)
	}
	f := &flow{t: t, env: env}
	f.task = f.find(alice, "vip_large_withdraw").Id
	return f
}

func (f *flow) find(user, typ string) *pb.TaskSummary {
	f.t.Helper()
	for _, scope := range []string{"mine", "claimable"} {
		r, err := taskservicelogic.NewListTasksLogic(rpctest.As(user), f.env.Svc).ListTasks(&pb.ListTasksReq{Scope: scope, TaskType: typ})
		if err != nil {
			f.t.Fatal(err)
		}
		for _, it := range r.Items {
			if it.Status != pb.TaskStatus_TASK_STATUS_SOLVED {
				return it
			}
		}
	}
	return nil
}

func (f *flow) form(over map[string]any) map[string]any {
	m := map[string]any{"job_name": "关怀礼", "gift_set_id": "000123", "distribute_logic": "birthday", "distribution_date": f.env.Now().Add(time.Hour).UnixMilli(),
		"expire_type": 2, "expire_days": 7, "remark": "净提现关怀"}
	for k, v := range over {
		m[k] = v
	}
	return m
}

func (f *flow) req(action string, taskID int64, o *pb.ObjectView, form map[string]any, note string) *pb.InvokeActionReq {
	f.n++
	in, _ := json.Marshal(map[string]any{"form": form, "note": note})
	r := &pb.InvokeActionReq{Action: action, InputJson: in, IdemKey: fmt.Sprintf("k%d", f.n), Origin: &pb.Origin{TaskId: taskID}}
	if o != nil {
		r.Object, r.ExpectRevision = o.Ref, o.Revision
	}
	return r
}

func (f *flow) invoke(user string, r *pb.InvokeActionReq) (*pb.InvokeActionResp, error) {
	return NewInvokeActionLogic(rpctest.As(user), f.env.Svc).InvokeAction(r)
}

func (f *flow) must(user string, r *pb.InvokeActionReq) *pb.ObjectView {
	f.t.Helper()
	out, err := f.invoke(user, r)
	if err != nil || out.Object == nil {
		f.t.Fatalf("%s by %s: %v %v", r.Action, user, out.GetMessage(), err)
	}
	return out.Object
}

func (f *flow) get(user string, ref *pb.ObjectRef) *pb.ObjectView {
	f.t.Helper()
	v, err := NewGetObjectLogic(rpctest.As(user), f.env.Svc).GetObject(&pb.GetObjectReq{Ref: ref})
	if err != nil {
		f.t.Fatal(err)
	}
	return v
}

func (f *flow) claim(user string) {
	f.t.Helper()
	t := f.find(user, "vip_gift_request")
	if _, err := taskservicelogic.NewClaimTaskLogic(rpctest.As(user), f.env.Svc).ClaimTask(&pb.TaskIdReq{Id: t.Id}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *flow) tick(d time.Duration) {
	f.t.Helper()
	f.env.Advance(d)
	if err := f.env.Ticker.Tick(rpctest.As("")); err != nil {
		f.t.Fatal(err)
	}
}

type data struct {
	Form struct {
		JobName     string   `json:"job_name"`
		SiteID      string   `json:"site_id"`
		GiftSetID   string   `json:"gift_set_id"`
		GiftSetName string   `json:"gift_set_name"`
		UserIDs     []string `json:"user_ids"`
	} `json:"form"`
	Note   string `json:"note"`
	Result struct {
		Users []struct{ UID, Status, Reason string } `json:"users"`
	} `json:"result"`
}

func dataOf(t *testing.T, v *pb.ObjectView) data {
	t.Helper()
	var d data
	if err := json.Unmarshal(v.DataJson, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func wantCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if status.Code(err) != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}

// 主流程：提交 → 驳回 → 修改重提 → COE 修改并通过 → 建单 → 到时间查询到结果。
func TestGiftFullFlow(t *testing.T) {
	f := newFlow(t)

	// 任务按钮来自节点配置；绑定值由服务端求好，是原始值而不是脱敏值
	s := f.find(alice, "vip_large_withdraw")
	if len(s.PluginActions) != 2 || s.PluginActions[0].Action != "gift.submit" || s.PluginActions[1].Action != "im.open" {
		t.Fatalf("plugin actions: %v", s.PluginActions)
	}
	o, err := NewOpenActionLogic(rpctest.As(alice), f.env.Svc).OpenAction(&pb.OpenActionReq{Action: "gift.submit", Origin: &pb.Origin{TaskId: f.task}})
	if err != nil || o.Object != nil || len(o.Bound) != 4 || o.Bound[0].Display != "10000001" || o.Bound[0].Editable || !o.Bound[3].Editable {
		t.Fatalf("open: %v %v", o, err)
	}

	// 前端伪造只读参数不生效
	v := f.must(alice, f.req("gift.submit", f.task, nil, f.form(map[string]any{"user_ids": []string{"99999999"}, "site_id": "EU", "gift_set_name": "伪造"}), ""))
	if d := dataOf(t, v); d.Form.UserIDs[0] != "10000001" || d.Form.SiteID != "BYBIT" || d.Form.GiftSetName != "生日礼盒 A（示例）" {
		t.Fatalf("bound values were overridden: %+v", d.Form)
	}
	if v.Phase != pb.Phase_PHASE_IN_PROGRESS || v.Status != "pending_review" || !slices.Equal(v.AllowedActions, []string{"gift.withdraw"}) {
		t.Fatalf("after submit: %v", v)
	}

	// 发放逻辑只能是三种之一
	if r, err := f.invoke(alice, f.req("gift.submit", f.task, nil, f.form(map[string]any{"distribute_logic": "other"}), "")); err != nil || r.Message != "请选择发放逻辑" {
		t.Fatalf("unknown distribute logic: %v %v", r, err)
	}

	// 没认领不能审批；认领后可以
	_, err = f.invoke(frank, f.req("gift.approve", 0, v, nil, ""))
	wantCode(t, err, codes.PermissionDenied)
	f.claim(frank)
	if c := f.get(frank, v.Ref); !slices.Equal(c.AllowedActions, []string{"gift.approve", "gift.reject"}) {
		t.Fatalf("coe actions: %v", c.AllowedActions)
	}
	_, err = f.invoke(grace, f.req("gift.approve", 0, v, nil, ""))
	wantCode(t, err, codes.PermissionDenied)
	_, err = f.invoke(alice, f.req("gift.approve", 0, v, nil, ""))
	wantCode(t, err, codes.PermissionDenied)

	// 驳回必须写原因；驳回后审批任务退回申请人
	if r, err := f.invoke(frank, f.req("gift.reject", 0, v, nil, " ")); err != nil || r.Result != pb.InvokeResult_INVOKE_RESULT_REJECTED {
		t.Fatalf("reject without a reason: %v %v", r, err)
	}
	v = f.must(frank, f.req("gift.reject", 0, v, nil, "套组不合适"))
	if v.Phase != pb.Phase_PHASE_REJECTED {
		t.Fatalf("after reject: %v", v)
	}
	back := f.find(alice, "vip_gift_request")
	if back == nil || back.NodeId != "rm" || back.AssigneeId != alice || back.PluginActions[0].Action != "gift.resubmit" {
		t.Fatalf("task was not returned to the applicant: %v", back)
	}
	v = f.get(alice, v.Ref)
	if !slices.Equal(v.AllowedActions, []string{"gift.resubmit", "gift.withdraw"}) || dataOf(t, v).Note != "套组不合适" {
		t.Fatalf("rejected view: %v", v)
	}

	// 重提：同一单号，内容版本加一；用旧版本操作会被拒
	stale := v
	id := v.Ref.Id
	v = f.must(alice, f.req("gift.resubmit", 0, v, f.form(map[string]any{"gift_set_id": "000124"}), ""))
	if v.Ref.Id != id || v.Revision != 2 || v.Status != "pending_review" {
		t.Fatalf("after resubmit: %v", v)
	}
	f.claim(grace)
	_, err = f.invoke(grace, f.req("gift.approve", 0, stale, nil, ""))
	wantCode(t, err, codes.Aborted)

	// COE 修改后直接通过；UID 等只读参数 COE 也改不了
	v = f.must(grace, f.req("gift.approve", 0, v, f.form(map[string]any{"gift_set_id": "000130", "user_ids": []string{"1"}}), ""))
	if d := dataOf(t, v); v.Revision != 3 || d.Form.GiftSetID != "000130" || d.Form.UserIDs[0] != "10000001" {
		t.Fatalf("after approve: %v %+v", v, d)
	}
	if f.find(grace, "vip_gift_request") != nil {
		t.Fatal("review task should be closed")
	}

	// 建单由后台立即完成；到发放时间前不轮询，到了之后查到结果
	v = f.get(alice, v.Ref)
	if v.Status != "scheduled" || v.ExternalId == "" {
		t.Fatalf("after dispatch: %v", v)
	}
	f.tick(30 * time.Minute)
	if f.get(alice, v.Ref).Status != "scheduled" {
		t.Fatal("finished before the distribution date")
	}
	f.tick(31 * time.Minute)
	v = f.get(alice, v.Ref)
	if v.Phase != pb.Phase_PHASE_SUCCEEDED || dataOf(t, v).Result.Users[0].Status != "done" || len(v.AllowedActions) != 0 {
		t.Fatalf("result: %v", v)
	}
	var h []string
	for _, e := range v.History {
		h = append(h, e.Action)
	}
	if want := []string{"gift.submit", "gift.reject", "gift.resubmit", "gift.approve", "system.dispatched", "system.finished"}; !slices.Equal(h, want) {
		t.Fatalf("history %v", h)
	}
	if calls, jobs := f.env.VipOps.Stats(); calls != 1 || jobs != 1 {
		t.Fatalf("calls=%d jobs=%d", calls, jobs)
	}

	// RM 的申请列表与 COE 的审批列表都能查到；来源任务也能查到
	for _, q := range []struct {
		user string
		req  *pb.ListObjectsReq
	}{{alice, &pb.ListObjectsReq{}}, {frank, &pb.ListObjectsReq{Scope: "reviewed"}}, {grace, &pb.ListObjectsReq{Scope: "reviewed"}}, {alice, &pb.ListObjectsReq{Scope: "task", TaskId: f.task}}} {
		if r, err := NewListObjectsLogic(rpctest.As(q.user), f.env.Svc).ListObjects(q.req); err != nil || len(r.Items) != 1 {
			t.Fatalf("list %v as %s: %v %v", q.req, q.user, r, err)
		}
	}
	_, err = NewGetObjectLogic(rpctest.As(bob), f.env.Svc).GetObject(&pb.GetObjectReq{Ref: v.Ref})
	wantCode(t, err, codes.PermissionDenied)
}

// 重复点击、并发提交都只产生一张申请单。
func TestSubmitOnce(t *testing.T) {
	f := newFlow(t)
	r := f.req("gift.submit", f.task, nil, f.form(nil), "")
	var wg sync.WaitGroup
	ids := make([]string, 8)
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if out, err := f.invoke(alice, r); err == nil && out.Object != nil {
				ids[i] = out.Object.Ref.Id
			} else {
				ids[i] = fmt.Sprint(out.GetMessage(), err)
			}
		}()
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] || id == "" {
			t.Fatalf("same idem_key produced %v", ids)
		}
	}
	// 审批按钮连点：同样返回同一个结果，只建一个发放任务
	v := f.get(alice, &pb.ObjectRef{Type: "gift_request", Id: ids[0]})
	f.claim(frank)
	ap := f.req("gift.approve", 0, v, nil, "")
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if out, err := f.invoke(frank, ap); err != nil || out.Object == nil {
				t.Errorf("repeated approval: %v %v", out, err)
			}
		}()
	}
	wg.Wait()
	if _, jobs := f.env.VipOps.Stats(); jobs != 1 {
		t.Fatalf("jobs = %d", jobs)
	}
	// 同一个键、不同内容：拒绝
	other := f.req("gift.submit", f.task, nil, f.form(map[string]any{"remark": "别的"}), "")
	other.IdemKey = r.IdemKey
	_, err := f.invoke(alice, other)
	wantCode(t, err, codes.InvalidArgument)
	// 换一个键：任务已有进行中的申请
	if out, err := f.invoke(alice, f.req("gift.submit", f.task, nil, f.form(nil), "")); err != nil || out.Result != pb.InvokeResult_INVOKE_RESULT_REJECTED {
		t.Fatalf("second request: %v %v", out, err)
	}
	// 别人用同一个键拿不到这张单据
	_, err = f.invoke(bob, r)
	wantCode(t, err, codes.PermissionDenied)
}

// 两个标签页用不同的幂等键同时提交：也只有一张。
func TestSubmitConcurrentTabs(t *testing.T) {
	f := newFlow(t)
	reqs := []*pb.InvokeActionReq{f.req("gift.submit", f.task, nil, f.form(nil), ""), f.req("gift.submit", f.task, nil, f.form(nil), ""), f.req("gift.submit", f.task, nil, f.form(nil), "")}
	var wg sync.WaitGroup
	for _, r := range reqs {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = f.invoke(alice, r) }()
	}
	wg.Wait()
	r, err := NewListObjectsLogic(rpctest.As(alice), f.env.Svc).ListObjects(&pb.ListObjectsReq{})
	if err != nil || len(r.Items) != 1 {
		t.Fatalf("got %d objects, %v", len(r.GetItems()), err)
	}
}

// 建单超时：业务方其实建成了。重试用同一单号，只有一个发放任务。
func TestDispatchTimeout(t *testing.T) {
	f := newFlow(t)
	v := f.must(alice, f.req("gift.submit", f.task, nil, f.form(map[string]any{"remark": "模拟超时"}), ""))
	f.claim(frank)
	v = f.must(frank, f.req("gift.approve", 0, v, nil, ""))
	v = f.get(alice, v.Ref)
	if v.Status != "dispatching" || v.Phase != pb.Phase_PHASE_IN_PROGRESS || v.LastError == "" {
		t.Fatalf("a timeout is not a failure: %v", v)
	}
	f.tick(6 * time.Second)
	v = f.get(alice, v.Ref)
	if v.Status != "dispatching" && v.Status != "scheduled" || v.ExternalId == "" || v.LastError != "" {
		t.Fatalf("after retry: %v", v)
	}
	f.tick(time.Second)
	if calls, jobs := f.env.VipOps.Stats(); f.get(alice, v.Ref).Status != "scheduled" || calls != 2 || jobs != 1 {
		t.Fatalf("calls=%d jobs=%d", calls, jobs)
	}
}

// 业务方明确拒绝：重新生成审批任务，COE 修改后用原单号再建。
func TestDispatchRefused(t *testing.T) {
	f := newFlow(t)
	v := f.must(alice, f.req("gift.submit", f.task, nil, f.form(map[string]any{"remark": "模拟拒绝"}), ""))
	id := v.Ref.Id
	f.claim(frank)
	f.must(frank, f.req("gift.approve", 0, v, nil, ""))
	v = f.get(alice, v.Ref)
	if v.Status != "dispatch_rejected" || v.LastError == "" {
		t.Fatalf("after refusal: %v", v)
	}
	f.claim(grace)
	v = f.must(grace, f.req("gift.approve", 0, v, f.form(map[string]any{"remark": "换一个原因"}), ""))
	if v = f.get(alice, v.Ref); v.Ref.Id != id || v.Status != "scheduled" || v.LastError != "" {
		t.Fatalf("after the second approval: %v", v)
	}
}

// 部分 UID 失败，以及没有绑定站点时由 RM 选择。
func TestPartialAndWithdraw(t *testing.T) {
	f := newFlow(t)
	ctx := rpctest.As(bob)
	if _, err := f.env.Sources.Push(ctx, source.Envelope{TaskType: "vip_large_withdraw", Key: "W2", Op: source.OpUpsert,
		OccurredAt: f.env.Now().UnixMilli(), Fields: []byte(`{"uid":"10000003, 10000004"}`)}); err != nil {
		t.Fatal(err)
	}
	// uid 字段带两个 UID，关系查不到人，交给兜底人 lead
	lead := "lead@example.com"
	src := f.find(lead, "vip_large_withdraw")
	if out, err := f.invoke(lead, f.req("gift.submit", src.Id, nil, f.form(nil), "")); err != nil || out.Message == "" {
		t.Fatalf("site is required: %v %v", out, err)
	}
	v := f.must(lead, f.req("gift.submit", src.Id, nil, f.form(map[string]any{"site_id": "EU", "gift_set_id": "000201"}), ""))
	f.claim(frank)
	f.must(frank, f.req("gift.approve", 0, v, nil, ""))
	f.tick(61 * time.Minute)
	v = f.get(lead, v.Ref)
	if v.Phase != pb.Phase_PHASE_PARTIAL {
		t.Fatalf("want partial: %v", v)
	}

	// 撤回：审批任务关闭，COE 不能再审批
	w := f.must(alice, f.req("gift.submit", f.task, nil, f.form(nil), ""))
	f.claim(frank)
	_, err := f.invoke(frank, f.req("gift.withdraw", 0, w, nil, ""))
	wantCode(t, err, codes.PermissionDenied)
	w = f.must(alice, f.req("gift.withdraw", 0, w, nil, ""))
	if w.Phase != pb.Phase_PHASE_CANCELED || f.find(frank, "vip_gift_request") != nil {
		t.Fatalf("after withdraw: %v", w)
	}
	_, err = f.invoke(frank, f.req("gift.approve", 0, w, nil, ""))
	if err == nil {
		t.Fatal("approved a withdrawn request")
	}
	// 撤回后可以重新申请
	f.must(alice, f.req("gift.submit", f.task, nil, f.form(nil), ""))
}

// 表单选项走同一个网关；没有启用的动作、别人的任务都不能调用。
func TestReadAndAccess(t *testing.T) {
	f := newFlow(t)
	in, _ := json.Marshal(map[string]any{"site_id": "EU"})
	r, err := f.invoke(alice, &pb.InvokeActionReq{Action: "gift.options", InputJson: in, Origin: &pb.Origin{TaskId: f.task}})
	var opt struct {
		Sites    []string              `json:"sites"`
		GiftSets []struct{ ID string } `json:"gift_sets"`
	}
	if err != nil || json.Unmarshal(r.DataJson, &opt) != nil || len(opt.Sites) != 2 || len(opt.GiftSets) != 2 || opt.GiftSets[0].ID != "000201" {
		t.Fatalf("options: %v %v", r, err)
	}
	_, err = f.invoke(bob, &pb.InvokeActionReq{Action: "gift.options", Origin: &pb.Origin{TaskId: f.task}})
	wantCode(t, err, codes.PermissionDenied)
	_, err = f.invoke(bob, f.req("gift.submit", f.task, nil, f.form(nil), ""))
	wantCode(t, err, codes.PermissionDenied)
	_, err = NewOpenActionLogic(rpctest.As(alice), f.env.Svc).OpenAction(&pb.OpenActionReq{Action: "gift.approve", Origin: &pb.Origin{TaskId: f.task}})
	wantCode(t, err, codes.FailedPrecondition)
	_, err = f.invoke(alice, f.req("gift.nope", f.task, nil, nil, ""))
	wantCode(t, err, codes.NotFound)
}

// 业务方的状态变化通知：只是「该查了」的提示，平台立即查一次，状态仍以查询结果为准。
func TestNotifyPullsSyncForward(t *testing.T) {
	f := newFlow(t)
	ctx := rpctest.As("")
	plugins := f.env.Svc.Plugins
	v := f.must(alice, f.req("gift.submit", f.task, nil, f.form(nil), ""))

	// 审批中没有后台处理，通知什么也不做。
	if err := plugins.Notify(ctx, "gift", v.Ref.Id); err != nil {
		t.Fatal(err)
	}
	if q := f.env.VipOps.Queries(); q != 0 {
		t.Fatalf("queried %d times while under review", q)
	}
	f.claim(frank)
	f.must(frank, f.req("gift.approve", 0, v, nil, ""))
	v = f.get(alice, v.Ref)
	before := f.env.VipOps.Queries()
	if v.Status != "scheduled" || before == 0 {
		t.Fatalf("after approval: %v, queries %d", v, before)
	}

	// 下次查询在一小时后；通知让平台现在就查。重复通知各查一次，不会写错状态。
	for range 2 {
		if err := plugins.Notify(ctx, "gift", v.Ref.Id); err != nil {
			t.Fatal(err)
		}
	}
	if q := f.env.VipOps.Queries(); q != before+2 {
		t.Fatalf("queries %d, want %d", q, before+2)
	}
	if got := f.get(alice, v.Ref); got.Status != "scheduled" || got.LastError != "" {
		t.Fatalf("a notification carries no state: %v", got)
	}

	// 到了发放时间：已经到期的单据交给定时器，通知不重复处理。
	f.env.Advance(time.Hour + time.Second)
	if err := plugins.Notify(ctx, "gift", v.Ref.Id); err != nil {
		t.Fatal(err)
	}
	if got := f.get(alice, v.Ref); got.Status != "scheduled" {
		t.Fatalf("a due object is left to the ticker: %v", got)
	}
	f.tick(0)
	done := f.get(alice, v.Ref)
	if done.Phase != pb.Phase_PHASE_SUCCEEDED {
		t.Fatalf("after the tick: %v", done)
	}
	// 终态之后的通知被忽略；不存在的单号报错。
	q := f.env.VipOps.Queries()
	if err := plugins.Notify(ctx, "gift", v.Ref.Id); err != nil || f.env.VipOps.Queries() != q {
		t.Fatalf("notify after the end: %v", err)
	}
	if err := plugins.Notify(ctx, "gift", "GR-missing"); err == nil {
		t.Fatal("unknown object accepted")
	}
}
