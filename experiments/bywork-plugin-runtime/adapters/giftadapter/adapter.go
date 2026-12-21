// Package giftadapter puts the existing request-gift service behind the
// external process adapter contract. The gift service code is used as is
// (copied unchanged into third_party); the adapter only translates.
//
// It is the level 4 example: the business system keeps its own state machine
// (direct dispatch or ITSM approval, then VIP OPS), and the platform only
// starts it from a person's confirmed submit, mirrors normalized states,
// collects a person's decision when the request is returned, and shows stages.
package giftadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	gr "bywork.internal/plugins/request-gift/giftrequest"

	"bywork.internal/pluginruntime/contract"
)

const (
	ProcessType = "request_gift.gift_request"
	Source      = "request-gift"
)

// Adapter implements contract.ProcessAdapter and contract.Invoker (for the AI tools).
type Adapter struct {
	Svc   *gr.Service
	Tools gr.Tools
	Sink  contract.PlatformSink
	// Drop, if set, decides whether to lose a status callback (tests use it to simulate loss).
	Drop func(ev contract.StatusEvent) bool
	form json.RawMessage
}

// New wraps svc. Its repository is decorated so every state change becomes a
// status event; the gift service itself is not modified.
func New(svc *gr.Service, profiles gr.VIPProfiles, sink contract.PlatformSink) (*Adapter, error) {
	a := &Adapter{Svc: svc, Sink: sink}
	svc.Repo = &observingRepo{Repository: svc.Repo, a: a}
	a.Tools = gr.Tools{Svc: svc, Profiles: profiles}
	schema, err := svc.Schemas.Current(context.Background())
	if err != nil {
		return nil, err
	}
	a.form = FormJSON(schema)
	return a, nil
}

func (a *Adapter) Describe() contract.ProcessDescriptor {
	return contract.ProcessDescriptor{
		Type: ProcessType,
		Stages: []contract.StageDef{
			{Key: "itsm_approval", Label: "等待 ITSM 审批"},
			{Key: "itsm_retry", Label: "ITSM 建单重试"},
			{Key: "returned", Label: "退回待修改"},
			{Key: "dispatching", Label: "VIP OPS 下发中"},
			{Key: "dispatch_followup", Label: "下发超时，转人工跟进"},
			{Key: "done", Label: "完成"},
		},
		StartForm:          a.form,
		StartRequiresHuman: true,
		HumanForms:         map[string]json.RawMessage{"resubmit": a.form},
		SupportsCancel:     false,
	}
}

// Start submits the gift request. The platform has already verified the
// person's confirmation token; the service still re-checks role and form.
func (a *Adapter) Start(ctx context.Context, req contract.StartRequest) (string, error) {
	var fields map[string]any
	if err := json.Unmarshal(req.Input, &fields); err != nil {
		return "", err
	}
	r, err := a.Svc.Submit(ctx, gr.SubmitCommand{
		TaskID: req.TaskID, Actor: rm(req.Actor), Gesture: "click",
		IdempotencyKey: req.IdempotencyKey, TraceID: req.TraceID, Fields: fields,
	})
	if r != nil {
		return r.ID, nil // a downstream error after submit is a state, not a failed start
	}
	return "", err
}

func (a *Adapter) GetStatus(ctx context.Context, ref string) (contract.StatusEvent, error) {
	r, err := a.Svc.Repo.Get(ctx, ref)
	if err != nil {
		return contract.StatusEvent{}, err
	}
	ev, ok := event(r)
	if !ok {
		return contract.StatusEvent{}, fmt.Errorf("giftadapter: %s is still a draft", ref)
	}
	return ev, nil
}

func (a *Adapter) SubmitHuman(ctx context.Context, d contract.HumanDecision) error {
	if d.Key != "resubmit" {
		return fmt.Errorf("giftadapter: unknown human form %q", d.Key)
	}
	var fields map[string]any
	if err := json.Unmarshal(d.Fields, &fields); err != nil {
		return err
	}
	_, err := a.Svc.Resubmit(ctx, gr.ResubmitCommand{RequestID: d.Ref, Actor: rm(d.Actor), Gesture: "click", IdempotencyKey: d.IdempotencyKey, TraceID: d.IdempotencyKey, Fields: fields})
	return err
}

func (a *Adapter) Cancel(context.Context, string, string) error { return contract.ErrCancelUnsupported }

// Invoke serves the AI tools: three from the gift service, plus get_request_progress.
func (a *Adapter) Invoke(ctx context.Context, name string, input json.RawMessage, _ string, actor contract.Actor) (json.RawMessage, error) {
	if name == "request_gift.get_request_progress" {
		var in struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		r, err := a.Svc.Repo.FindOpenByTask(ctx, in.TaskID)
		if errors.Is(err, gr.ErrNotFound) || r == nil {
			return json.Marshal(map[string]any{"task_id": in.TaskID, "open_request": nil})
		}
		if err != nil {
			return nil, err
		}
		ev, _ := event(r)
		return json.Marshal(map[string]any{"task_id": in.TaskID, "request_id": r.ID, "gift_state": r.State, "state": ev.State, "stage": ev.Stage, "itsm_ticket_url": r.ITSMTicketURL, "reason": r.FailureReason})
	}
	out, err := a.Tools.Call(ctx, gr.Actor{ID: actor.ID, Kind: "agent", Permissions: actor.Permissions}, "agent", name, input)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func rm(a contract.Actor) gr.Actor {
	return gr.Actor{ID: a.ID, Kind: "rm", Permissions: a.Permissions}
}

// event maps the gift state machine to the normalized process states.
func event(r *gr.GiftRequest) (contract.StatusEvent, bool) {
	ev := contract.StatusEvent{Ref: r.ID, EventID: fmt.Sprintf("%s:v%d", r.ID, r.Version), Seq: int64(r.Version), Reason: r.FailureReason}
	switch r.State {
	case gr.StateDraft:
		return ev, false
	case gr.StatePendingApproval:
		ev.State, ev.Stage = contract.StateRunning, "itsm_approval"
	case gr.StateITSMCreateFailed:
		ev.State, ev.Stage = contract.StateRunning, "itsm_retry"
	case gr.StateReturned:
		ev.State, ev.Stage = contract.StateWaitingHuman, "returned"
	case gr.StateDispatching, gr.StateDispatchPending:
		ev.State, ev.Stage = contract.StateRunning, "dispatching"
	case gr.StateDispatchPendingTimeout:
		ev.State, ev.Stage = contract.StateRunning, "dispatch_followup"
	case gr.StateSuccess:
		ev.State, ev.Stage = contract.StateSucceeded, "done"
	case gr.StateFailed, gr.StateRejected:
		ev.State, ev.Stage = contract.StateFailed, "done"
	default:
		ev.State, ev.Stage = contract.StateRunning, string(r.State)
	}
	ev.Outputs, _ = json.Marshal(map[string]any{"gift_state": r.State, "round": r.Round, "itsm_ticket_id": r.ITSMTicketID, "dispatch_ref": r.DispatchRef})
	return ev, true
}

func (a *Adapter) emit(r *gr.GiftRequest) {
	ev, ok := event(r)
	if !ok || a.Sink == nil {
		return
	}
	if a.Drop != nil && a.Drop(ev) {
		return
	}
	ctx := context.Background()
	_ = a.Sink.OnStatus(ctx, Source, ev)
	if r.State == gr.StateReturned {
		prefill, _ := json.Marshal(r.Fields)
		_ = a.Sink.OnHumanRequest(ctx, Source, contract.HumanRequest{Ref: r.ID, Key: "resubmit", Seq: ev.Seq, Assignee: r.RMID, FormSchema: a.form, Prefill: prefill, Reason: r.FailureReason})
	}
}

type observingRepo struct {
	gr.Repository
	a *Adapter
}

func (o *observingRepo) Create(ctx context.Context, r *gr.GiftRequest) error {
	if err := o.Repository.Create(ctx, r); err != nil {
		return err
	}
	o.a.emit(r)
	return nil
}

func (o *observingRepo) Update(ctx context.Context, r *gr.GiftRequest) error {
	if err := o.Repository.Update(ctx, r); err != nil {
		return err
	}
	o.a.emit(r)
	return nil
}

// FormJSON converts the VIP OPS form schema into a flat JSON Schema form.
func FormJSON(s gr.FormSchema) json.RawMessage {
	props := map[string]any{}
	var required []string
	for _, f := range s.Fields {
		p := map[string]any{"title": f.Label}
		switch f.Type {
		case "enum":
			p["type"], p["enum"] = "string", f.Options
		case "number":
			p["type"] = "number"
			if f.Min != nil {
				p["minimum"] = *f.Min
			}
			if f.Max != nil {
				p["maximum"] = *f.Max
			}
		case "date":
			p["type"], p["format"] = "string", "date"
		default:
			p["type"] = "string"
			if f.MaxLen > 0 {
				p["maxLength"] = f.MaxLen
			}
		}
		if f.ReadOnly {
			p["readOnly"] = true
		}
		if f.Sensitive {
			p["x-sensitive"] = true
		}
		props[f.Key] = p
		if f.Required {
			required = append(required, f.Key)
		}
	}
	b, _ := json.Marshal(map[string]any{"type": "object", "properties": props, "required": required})
	return b
}
