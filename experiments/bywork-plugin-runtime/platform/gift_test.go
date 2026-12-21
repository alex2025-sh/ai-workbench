package platform

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	gr "bywork.internal/plugins/request-gift/giftrequest"

	"bywork.internal/pluginruntime/contract"
	"bywork.internal/pluginruntime/plugins"
	"bywork.internal/pluginruntime/process"
)

const giftProcess = "request_gift.gift_request"

func giftPlatform(t *testing.T) (*Platform, *giftEnv) {
	t.Helper()
	p := newPlatform(t)
	g := newGiftService(t, p)
	install(t, p, plugins.Manifest("request-gift", nil))
	return p, g
}

// decide answers an open human task the way the shell would: the person sees
// the form, the shell gets a token for exactly these values, then submits.
func decide(t *testing.T, p *Platform, ht process.HumanTask, person contract.Actor, fields map[string]any) *process.Instance {
	t.Helper()
	raw := mustJSON(fields)
	tok, err := p.Tokens.Issue(person, ht.ID, "decide", contract.Hash(raw))
	if err != nil {
		t.Fatal(err)
	}
	inst, err := p.Tracker.Decide(context.Background(), ht.ID, person, raw, tok)
	if err != nil {
		t.Fatal(err)
	}
	return inst
}

func onlyHumanTask(t *testing.T, p *Platform, key string) process.HumanTask {
	t.Helper()
	open := p.Tracker.OpenHumanTasks("rm-amy")
	if len(open) != 1 || open[0].Key != key {
		t.Fatalf("open human tasks %+v, want one %q", open, key)
	}
	return open[0]
}

func birthday(t *testing.T, p *Platform, taskID, uid string) string {
	t.Helper()
	runs, err := p.Engine.Ingest(context.Background(), envelope("vip.birthday_upcoming", "evt-"+taskID, map[string]string{"task_id": taskID, "uid": uid, "rm": "rm-amy"}))
	if err != nil || len(runs) != 1 {
		t.Fatalf("ingest %v %v", runs, err)
	}
	r := runs[0]
	if r.Waiting["gift"] != "external_process" {
		t.Fatalf("run should wait at the gift node: %+v", r)
	}
	return r.ID
}

func instanceOf(t *testing.T, p *Platform, taskID string) *process.Instance {
	t.Helper()
	insts := p.Tracker.ByTask(taskID)
	if len(insts) != 1 {
		t.Fatalf("instances for %s: %d", taskID, len(insts))
	}
	return insts[0]
}

// Level 4, workflow entry, direct-dispatch path: a birthday event starts the
// run, the run asks the RM to confirm, the RM's confirmed submit starts the
// business process, and the business outcome continues the workflow.
func TestGiftWorkflowDirectDispatch(t *testing.T) {
	p, _ := giftPlatform(t)
	runID := birthday(t, p, "T1", "U1")

	ht := onlyHumanTask(t, p, "start")
	if string(ht.Prefill) != `{"uid":"U1"}` {
		t.Fatalf("prefill %s", ht.Prefill)
	}
	inst := decide(t, p, ht, amy, giftFields("U1"))
	if inst.State != contract.StateSucceeded || inst.StageLabel != "完成" || inst.StartedBy.ID != "rm-amy" {
		t.Fatalf("instance %+v", inst)
	}
	r := p.Engine.Runs[runID]
	if r.Status != "completed" || r.Resolution != "gift_sent" {
		t.Fatalf("run %s %s %v", r.Status, r.Resolution, r.Trail)
	}
	if p.Tracker.Stats.Early == 0 {
		t.Fatal("the direct dispatch finishes inside Start, so its events arrive before the ref is known")
	}
}

// ITSM path: the platform only mirrors the business state and its stage labels.
func TestGiftWorkflowITSMApproval(t *testing.T) {
	p, g := giftPlatform(t)
	runID := birthday(t, p, "T2", "U2")
	inst := decide(t, p, onlyHumanTask(t, p, "start"), amy, giftFields("U2"))
	if inst.State != contract.StateRunning || inst.StageLabel != "等待 ITSM 审批" {
		t.Fatalf("instance %+v", inst)
	}
	if r := p.Engine.Runs[runID]; r.Status != "running" || r.Waiting["gift"] != "external_process" {
		t.Fatalf("the run waits while ITSM decides: %+v", r)
	}
	// While it is open, the AI reads progress from the business tool through the router.
	a := p.Reg.Activate(registryTaskSession("vip_birthday"))
	out, err := p.Router.Call(context.Background(), contract.CallerAgent, &a, "request_gift.get_request_progress", mustJSON(map[string]string{"task_id": "T2"}), "k", contract.Actor{ID: "rm-amy", Kind: "agent"})
	var prog map[string]any
	_ = json.Unmarshal(out, &prog)
	if err != nil || prog["state"] != "running" || prog["stage"] != "itsm_approval" {
		t.Fatalf("progress %s %v", out, err)
	}
	if err := g.svc.OnITSMDecision(context.Background(), "tr", "ITSM-1", gr.DecisionApproved, "L2", "ok"); err != nil {
		t.Fatal(err)
	}
	if got := p.Tracker.Get(inst.Ref); got.State != contract.StateSucceeded {
		t.Fatalf("instance %+v", got)
	}
	if r := p.Engine.Runs[runID]; r.Resolution != "gift_sent" {
		t.Fatalf("run %+v", r)
	}
}

// Returned path: the business system asks for a person, the platform shows a
// form, the person resubmits, and a new approval round runs.
func TestGiftReturnedAndResubmitted(t *testing.T) {
	p, g := giftPlatform(t)
	ctx := context.Background()
	runID := birthday(t, p, "T2", "U2")
	inst := decide(t, p, onlyHumanTask(t, p, "start"), amy, giftFields("U2"))
	if err := g.svc.OnITSMDecision(ctx, "tr", "ITSM-1", gr.DecisionReturned, "L1", "金额太高"); err != nil {
		t.Fatal(err)
	}
	got := p.Tracker.Get(inst.Ref)
	if got.State != contract.StateWaitingHuman || got.Reason != "金额太高" {
		t.Fatalf("instance %+v", got)
	}
	ht := onlyHumanTask(t, p, "resubmit")
	var prefill map[string]any
	_ = json.Unmarshal(ht.Prefill, &prefill)
	if prefill["gift_item"] != "Wine Set" {
		t.Fatalf("the form should come prefilled with the last values: %s", ht.Prefill)
	}
	// Someone else can't answer it.
	bob := contract.Actor{ID: "rm-bob", Kind: "human", Permissions: amy.Permissions}
	tok, _ := p.Tokens.Issue(bob, ht.ID, "decide", contract.Hash(mustJSON(giftFields("U2"))))
	if _, err := p.Tracker.Decide(ctx, ht.ID, bob, mustJSON(giftFields("U2")), tok); err == nil {
		t.Fatal("only the assignee may answer")
	}
	fields := giftFields("U2")
	fields["amount_usd"] = 120.0
	decide(t, p, ht, amy, fields)
	if got := p.Tracker.Get(inst.Ref); got.State != contract.StateRunning || got.Stage != "itsm_approval" {
		t.Fatalf("instance %+v", got)
	}
	if err := g.svc.OnITSMDecision(ctx, "tr", "ITSM-2", gr.DecisionApproved, "L2", "ok"); err != nil {
		t.Fatal(err)
	}
	if r := p.Engine.Runs[runID]; r.Resolution != "gift_sent" {
		t.Fatalf("run %+v", r)
	}
	var outs map[string]any
	_ = json.Unmarshal(p.Tracker.Get(inst.Ref).Outputs, &outs)
	if outs["round"] != 2.0 {
		t.Fatalf("outputs %v", outs)
	}
}

// Rejected: the failed port continues the workflow.
func TestGiftRejected(t *testing.T) {
	p, g := giftPlatform(t)
	runID := birthday(t, p, "T2", "U2")
	decide(t, p, onlyHumanTask(t, p, "start"), amy, giftFields("U2"))
	if err := g.svc.OnITSMDecision(context.Background(), "tr", "ITSM-1", gr.DecisionRejected, "L2", "不符合"); err != nil {
		t.Fatal(err)
	}
	if r := p.Engine.Runs[runID]; r.Resolution != "gift_not_sent" {
		t.Fatalf("run %+v", r)
	}
}

// The task panel entry (no workflow): the person submits from the panel, and
// only a token issued to that person, for those values, starts the process.
func TestGiftFromTaskPanel(t *testing.T) {
	p, _ := giftPlatform(t)
	ctx := context.Background()
	in := mustJSON(giftFields("U1"))
	if _, err := p.Tokens.Issue(contract.Actor{ID: "rm-amy", Kind: "agent"}, "T3", "start:"+giftProcess, contract.Hash(in)); !errors.Is(err, process.ErrNotHuman) {
		t.Fatalf("an agent must not get a token: %v", err)
	}
	if _, err := p.Tracker.StartFromWorkflow(ctx, giftProcess, "T3", in, "wf-1"); !errors.Is(err, process.ErrHumanRequired) {
		t.Fatalf("a workflow must not start it directly: %v", err)
	}
	tok, _ := p.Tokens.Issue(amy, "T3", "start:"+giftProcess, contract.Hash(in))
	changed := giftFields("U1")
	changed["amount_usd"] = 4999.0
	if _, err := p.Tracker.StartFromUI(ctx, giftProcess, "T3", mustJSON(changed), amy, "ui-1", tok); !errors.Is(err, process.ErrTokenMismatch) {
		t.Fatalf("values changed after confirming: %v", err)
	}
	inst, err := p.Tracker.StartFromUI(ctx, giftProcess, "T3", in, amy, "ui-1", tok)
	if err != nil || inst.State != contract.StateSucceeded {
		t.Fatalf("%+v %v", inst, err)
	}
	if _, err := p.Tracker.StartFromUI(ctx, giftProcess, "T3", in, amy, "ui-2", tok); !errors.Is(err, process.ErrTokenUsed) {
		t.Fatalf("a token works once: %v", err)
	}
	p.Clock.Advance(11 * time.Minute)
	tok2, _ := p.Tokens.Issue(amy, "T3", "start:"+giftProcess, contract.Hash(in))
	p.Clock.Advance(11 * time.Minute)
	if _, err := p.Tracker.StartFromUI(ctx, giftProcess, "T3", in, amy, "ui-3", tok2); !errors.Is(err, process.ErrTokenExpired) {
		t.Fatalf("a token expires: %v", err)
	}
	// After it finishes, the business tool no longer finds an open request for
	// the task; the platform's mirror still has it.
	a := p.Reg.Activate(registryTaskSession("vip_birthday"))
	out, err := p.Router.Call(ctx, contract.CallerAgent, &a, "request_gift.get_request_progress", mustJSON(map[string]string{"task_id": "T3"}), "k", contract.Actor{ID: "rm-amy", Kind: "agent"})
	if err != nil || string(out) != `{"open_request":null,"task_id":"T3"}` {
		t.Fatalf("progress %s %v", out, err)
	}
	if insts := p.Tracker.ByTask("T3"); len(insts) != 1 || insts[0].State != contract.StateSucceeded {
		t.Fatalf("mirror %+v", insts)
	}
}

// Lost callbacks are repaired by polling; duplicates and stale events are absorbed.
func TestLostDuplicateAndStaleCallbacks(t *testing.T) {
	p, g := giftPlatform(t)
	ctx := context.Background()
	runID := birthday(t, p, "T2", "U2")
	decide(t, p, onlyHumanTask(t, p, "start"), amy, giftFields("U2"))
	inst := instanceOf(t, p, "T2")

	g.adapter.Drop = func(contract.StatusEvent) bool { return true } // the callback channel goes down
	if err := g.svc.OnITSMDecision(ctx, "tr", "ITSM-1", gr.DecisionApproved, "L2", "ok"); err != nil {
		t.Fatal(err)
	}
	if got := p.Tracker.Get(inst.Ref); got.State != contract.StateRunning {
		t.Fatalf("callbacks were lost, the mirror is behind: %+v", got)
	}
	p.Clock.Advance(14 * time.Minute)
	if n := p.Tracker.PollDue(ctx); n != 0 {
		t.Fatalf("too early to poll: %d", n)
	}
	p.Clock.Advance(2 * time.Minute)
	if n := p.Tracker.PollDue(ctx); n != 1 {
		t.Fatalf("polled %d", n)
	}
	got := p.Tracker.Get(inst.Ref)
	if got.State != contract.StateSucceeded {
		t.Fatalf("poll repaired the state: %+v", got)
	}
	if r := p.Engine.Runs[runID]; r.Resolution != "gift_sent" {
		t.Fatalf("run %+v", r)
	}
	// A late duplicate of an event already seen, and an old event under a new id.
	last := got.History[len(got.History)-1]
	_ = p.Tracker.OnStatus(ctx, "callback", last)
	old := got.History[0]
	old.EventID = "replayed-from-a-queue"
	old.State = contract.StateRunning
	_ = p.Tracker.OnStatus(ctx, "callback", old)
	if p.Tracker.Stats.Duplicates != 1 || p.Tracker.Stats.Stale != 1 {
		t.Fatalf("stats %+v", p.Tracker.Stats)
	}
	if p.Tracker.Get(inst.Ref).State != contract.StateSucceeded {
		t.Fatal("a terminal state never goes back")
	}
	if p.Tracker.PollDue(ctx) != 0 {
		t.Fatal("finished instances are not polled")
	}
	// The same event delivered twice starts one run.
	runs, _ := p.Engine.Ingest(ctx, envelope("vip.birthday_upcoming", "evt-T2", map[string]string{"task_id": "T2", "uid": "U2", "rm": "rm-amy"}))
	if len(runs) != 0 {
		t.Fatalf("duplicate envelope started %d runs", len(runs))
	}
}

// The gift service has no cancel. The platform says so instead of pretending.
func TestCancelUnsupportedIsRecorded(t *testing.T) {
	p, _ := giftPlatform(t)
	birthday(t, p, "T2", "U2")
	decide(t, p, onlyHumanTask(t, p, "start"), amy, giftFields("U2"))
	inst := instanceOf(t, p, "T2")
	if err := p.Tracker.Cancel(context.Background(), inst.Ref, "客户已离开"); !errors.Is(err, contract.ErrCancelUnsupported) {
		t.Fatalf("%v", err)
	}
	got := p.Tracker.Get(inst.Ref)
	if got.CancelNote == "" || got.State != contract.StateRunning {
		t.Fatalf("instance %+v", got)
	}
}

// Retiring the plugin's publication stops new starts at the gate.
func TestUnpublishedProcessIsNotReachable(t *testing.T) {
	p := newPlatform(t)
	newGiftService(t, p)
	in := mustJSON(giftFields("U1"))
	tok, _ := p.Tokens.Issue(amy, "T3", "start:"+giftProcess, contract.Hash(in))
	if _, err := p.Tracker.StartFromUI(context.Background(), giftProcess, "T3", in, amy, "ui-1", tok); !errors.Is(err, process.ErrUnknownProcess) {
		t.Fatalf("an adapter that is registered but not published must not run: %v", err)
	}
}
