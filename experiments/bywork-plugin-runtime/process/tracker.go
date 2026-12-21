// Package process is the platform side of the external process adapter. The
// business system owns the state machine; the platform keeps a start record,
// the latest normalized state, stage progress, human tasks and history.
package process

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"bywork.internal/pluginruntime/contract"
)

// Instance is the platform's mirror of one business process.
type Instance struct {
	Ref         string                 `json:"ref"`
	ProcessType string                 `json:"process_type"`
	TaskID      string                 `json:"task_id"`
	StartedBy   contract.Actor         `json:"started_by"`
	State       contract.ProcessState  `json:"state"`
	Stage       string                 `json:"stage"`
	StageLabel  string                 `json:"stage_label"`
	Seq         int64                  `json:"seq"`
	Reason      string                 `json:"reason,omitempty"`
	Outputs     json.RawMessage        `json:"outputs,omitempty"`
	History     []contract.StatusEvent `json:"history"`
	LastUpdate  time.Time              `json:"last_update"`
	CancelNote  string                 `json:"cancel_note,omitempty"`
}

// HumanTask is a decision the business process asked a person for.
type HumanTask struct {
	ID         string          `json:"id"`
	Ref        string          `json:"ref"` // empty for a start confirmation created by a workflow
	Key        string          `json:"key"`
	Assignee   string          `json:"assignee"`
	FormSchema json.RawMessage `json:"form_schema"`
	Prefill    json.RawMessage `json:"prefill,omitempty"`
	Reason     string          `json:"reason,omitempty"`
	Done       bool            `json:"done"`
	// For start confirmations created by an external_process node.
	ProcessType string               `json:"process_type,omitempty"`
	TaskID      string               `json:"task_id,omitempty"`
	OnStart     func(inst *Instance) `json:"-"`
}

// Adapters resolves the adapter for a process type (by its registered endpoint).
type Adapters interface {
	Adapter(processType string) (contract.ProcessAdapter, bool)
}

// Tracker implements contract.PlatformSink.
type Tracker struct {
	mu        sync.Mutex
	adapters  Adapters
	tokens    *Tokens
	now       func() time.Time
	pollAfter time.Duration
	instances map[string]*Instance
	byIdem    map[string]string // start idempotency key -> ref
	inbox     map[string]bool   // source|event_id already seen
	early     map[string][]contract.StatusEvent
	human     map[string]*HumanTask
	humanSeen map[string]string // ref|key|seq -> human task id
	seq       int
	listeners []func(*Instance)

	Stats struct{ Duplicates, Stale, Early, Polls int }
}

func NewTracker(a Adapters, tokens *Tokens, now func() time.Time) *Tracker {
	return &Tracker{
		adapters: a, tokens: tokens, now: now, pollAfter: 15 * time.Minute,
		instances: map[string]*Instance{}, byIdem: map[string]string{}, inbox: map[string]bool{},
		early: map[string][]contract.StatusEvent{}, human: map[string]*HumanTask{}, humanSeen: map[string]string{},
	}
}

// OnChange registers a listener called after every state change (the workflow runtime uses it).
func (t *Tracker) OnChange(f func(*Instance)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.listeners = append(t.listeners, f)
}

var (
	ErrUnknownProcess = errors.New("process: unknown process type")
	ErrHumanRequired  = errors.New("process: this process only starts from a person's confirmed submit")
)

// StartFromUI starts a process from the shell's submit button. The token must
// have been issued to this person for this task, action and exact values.
func (t *Tracker) StartFromUI(ctx context.Context, processType, taskID string, input json.RawMessage, person contract.Actor, idemKey, token string) (*Instance, error) {
	if err := t.tokens.Verify(token, person, taskID, "start:"+processType, contract.Hash(input)); err != nil {
		return nil, err
	}
	return t.start(ctx, processType, taskID, input, person, idemKey)
}

// StartFromWorkflow starts a process from a workflow node. A process that
// declares StartRequiresHuman is refused here; the node must use a start
// confirmation human task instead.
func (t *Tracker) StartFromWorkflow(ctx context.Context, processType, taskID string, input json.RawMessage, idemKey string) (*Instance, error) {
	a, ok := t.adapters.Adapter(processType)
	if !ok {
		return nil, ErrUnknownProcess
	}
	if a.Describe().StartRequiresHuman {
		return nil, ErrHumanRequired
	}
	return t.start(ctx, processType, taskID, input, contract.Actor{ID: "workflow", Kind: "system"}, idemKey)
}

func (t *Tracker) start(ctx context.Context, processType, taskID string, input json.RawMessage, actor contract.Actor, idemKey string) (*Instance, error) {
	t.mu.Lock()
	if ref, ok := t.byIdem[idemKey]; ok {
		inst := t.instances[ref]
		t.mu.Unlock()
		return inst, nil
	}
	t.mu.Unlock()
	a, ok := t.adapters.Adapter(processType)
	if !ok {
		return nil, ErrUnknownProcess
	}
	d := a.Describe()
	if len(d.StartForm) > 0 {
		if err := contract.ValidateValues(d.StartForm, input); err != nil {
			return nil, err
		}
	}
	// External IO outside the lock: the adapter may call back into OnStatus before Start returns.
	ref, err := a.Start(ctx, contract.StartRequest{ProcessType: processType, TaskID: taskID, Input: input, IdempotencyKey: idemKey, Actor: actor, TraceID: idemKey})
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	if existing, ok := t.instances[ref]; ok { // adapter deduplicated the start
		t.byIdem[idemKey] = ref
		t.mu.Unlock()
		return existing, nil
	}
	inst := &Instance{Ref: ref, ProcessType: processType, TaskID: taskID, StartedBy: actor, State: contract.StateRunning, LastUpdate: t.now()}
	t.instances[ref] = inst
	t.byIdem[idemKey] = ref
	early := t.early[ref]
	delete(t.early, ref)
	t.mu.Unlock()
	for _, ev := range early {
		_ = t.OnStatus(ctx, "early", ev)
	}
	t.notify(inst)
	return t.Get(ref), nil
}

// OnStatus receives a status event (callback or poll result). Duplicates are
// absorbed, older sequence numbers ignored, and terminal states never regress.
func (t *Tracker) OnStatus(_ context.Context, source string, ev contract.StatusEvent) error {
	if !ev.State.Valid() {
		return fmt.Errorf("process: invalid state %q", ev.State)
	}
	t.mu.Lock()
	key := ev.Ref + "|" + ev.EventID
	if t.inbox[key] {
		t.Stats.Duplicates++
		t.mu.Unlock()
		return nil
	}
	t.inbox[key] = true
	inst, ok := t.instances[ev.Ref]
	if !ok {
		// The callback beat the start response. Hold it, unmarked, so the replay
		// after start applies it (a second early copy is then a duplicate).
		delete(t.inbox, key)
		t.early[ev.Ref] = append(t.early[ev.Ref], ev)
		t.Stats.Early++
		t.mu.Unlock()
		return nil
	}
	if ev.Seq <= inst.Seq || inst.State.Terminal() {
		t.Stats.Stale++
		t.mu.Unlock()
		return nil
	}
	inst.Seq, inst.State, inst.Stage, inst.Reason = ev.Seq, ev.State, ev.Stage, ev.Reason
	if len(ev.Outputs) > 0 {
		inst.Outputs = ev.Outputs
	}
	inst.StageLabel = t.stageLabel(inst.ProcessType, ev.Stage)
	inst.History = append(inst.History, ev)
	inst.LastUpdate = t.now()
	t.mu.Unlock()
	t.notify(inst)
	return nil
}

func (t *Tracker) stageLabel(processType, stage string) string {
	if a, ok := t.adapters.Adapter(processType); ok {
		for _, s := range a.Describe().Stages {
			if s.Key == stage {
				return s.Label
			}
		}
	}
	return stage
}

// OnHumanRequest turns a business request for a decision into a human task.
func (t *Tracker) OnHumanRequest(_ context.Context, _ string, req contract.HumanRequest) error {
	if err := contract.ValidateFlatForm(req.FormSchema); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	k := fmt.Sprintf("%s|%s|%d", req.Ref, req.Key, req.Seq)
	if _, ok := t.humanSeen[k]; ok {
		return nil
	}
	t.seq++
	id := fmt.Sprintf("HT-%d", t.seq)
	t.human[id] = &HumanTask{ID: id, Ref: req.Ref, Key: req.Key, Assignee: req.Assignee, FormSchema: req.FormSchema, Prefill: req.Prefill, Reason: req.Reason}
	t.humanSeen[k] = id
	return nil
}

// NewStartConfirmation creates the human task an external_process node uses
// when the process may only start from a person. onStart is called with the
// started instance.
func (t *Tracker) NewStartConfirmation(processType, taskID, assignee string, prefill json.RawMessage, onStart func(*Instance)) (*HumanTask, error) {
	a, ok := t.adapters.Adapter(processType)
	if !ok {
		return nil, ErrUnknownProcess
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seq++
	ht := &HumanTask{ID: fmt.Sprintf("HT-%d", t.seq), Key: "start", Assignee: assignee, FormSchema: a.Describe().StartForm, Prefill: prefill, ProcessType: processType, TaskID: taskID, OnStart: onStart}
	t.human[ht.ID] = ht
	return ht, nil
}

// Decide records a person's answer to a human task. The token binds the
// person, the human task and the exact values.
func (t *Tracker) Decide(ctx context.Context, humanTaskID string, person contract.Actor, fields json.RawMessage, token string) (*Instance, error) {
	t.mu.Lock()
	ht, ok := t.human[humanTaskID]
	t.mu.Unlock()
	if !ok || ht.Done {
		return nil, fmt.Errorf("process: human task %s is not open", humanTaskID)
	}
	if person.ID != ht.Assignee {
		return nil, fmt.Errorf("process: %s is assigned to %s", humanTaskID, ht.Assignee)
	}
	if err := t.tokens.Verify(token, person, humanTaskID, "decide", contract.Hash(fields)); err != nil {
		return nil, err
	}
	if err := contract.ValidateValues(ht.FormSchema, fields); err != nil {
		return nil, err
	}
	var inst *Instance
	if ht.Key == "start" && ht.Ref == "" {
		var err error
		inst, err = t.start(ctx, ht.ProcessType, ht.TaskID, fields, person, "start:"+humanTaskID)
		if err != nil {
			return nil, err
		}
		if ht.OnStart != nil {
			ht.OnStart(inst)
		}
	} else {
		t.mu.Lock()
		inst = t.instances[ht.Ref]
		t.mu.Unlock()
		if inst == nil {
			return nil, fmt.Errorf("process: unknown ref %s", ht.Ref)
		}
		a, _ := t.adapters.Adapter(inst.ProcessType)
		if err := a.SubmitHuman(ctx, contract.HumanDecision{Ref: ht.Ref, Key: ht.Key, Fields: fields, Actor: person, IdempotencyKey: humanTaskID}); err != nil {
			return nil, err
		}
	}
	t.mu.Lock()
	ht.Done = true
	t.mu.Unlock()
	return t.Get(inst.Ref), nil
}

// PollDue asks adapters for the state of instances that have not reported for
// pollAfter. It covers lost callbacks.
func (t *Tracker) PollDue(ctx context.Context) int {
	t.mu.Lock()
	var due []*Instance
	for _, inst := range t.instances {
		if !inst.State.Terminal() && t.now().Sub(inst.LastUpdate) >= t.pollAfter {
			due = append(due, inst)
		}
	}
	t.mu.Unlock()
	sort.Slice(due, func(i, j int) bool { return due[i].Ref < due[j].Ref })
	n := 0
	for _, inst := range due {
		a, ok := t.adapters.Adapter(inst.ProcessType)
		if !ok {
			continue
		}
		ev, err := a.GetStatus(ctx, inst.Ref)
		if err != nil {
			continue
		}
		t.mu.Lock()
		t.Stats.Polls++
		inst.LastUpdate = t.now()
		t.mu.Unlock()
		ev.EventID = fmt.Sprintf("poll:%d", ev.Seq)
		_ = t.OnStatus(ctx, "poll", ev)
		n++
	}
	return n
}

// Cancel asks the business system to stop. Unsupported cancels are recorded, not hidden.
func (t *Tracker) Cancel(ctx context.Context, ref, reason string) error {
	inst := t.Get(ref)
	if inst == nil {
		return fmt.Errorf("process: unknown ref %s", ref)
	}
	a, _ := t.adapters.Adapter(inst.ProcessType)
	err := a.Cancel(ctx, ref, reason)
	if errors.Is(err, contract.ErrCancelUnsupported) {
		t.mu.Lock()
		t.instances[ref].CancelNote = "cancel requested but the business process cannot be stopped: " + reason
		t.mu.Unlock()
	}
	return err
}

// Get returns a copy of an instance.
func (t *Tracker) Get(ref string) *Instance {
	t.mu.Lock()
	defer t.mu.Unlock()
	inst, ok := t.instances[ref]
	if !ok {
		return nil
	}
	c := *inst
	c.History = append([]contract.StatusEvent(nil), inst.History...)
	return &c
}

// OpenHumanTasks lists open human tasks for an assignee.
func (t *Tracker) OpenHumanTasks(assignee string) []HumanTask {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []HumanTask
	for _, ht := range t.human {
		if !ht.Done && ht.Assignee == assignee {
			out = append(out, *ht)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (t *Tracker) notify(inst *Instance) {
	t.mu.Lock()
	ls := append([]func(*Instance){}, t.listeners...)
	t.mu.Unlock()
	c := t.Get(inst.Ref)
	for _, f := range ls {
		f(c)
	}
}

// ByTask returns copies of the instances started for a task, oldest first. The
// platform keeps finished instances; a business system may not (the gift
// service only looks up open requests by task).
func (t *Tracker) ByTask(taskID string) []*Instance {
	t.mu.Lock()
	var refs []string
	for ref, inst := range t.instances {
		if inst.TaskID == taskID {
			refs = append(refs, ref)
		}
	}
	t.mu.Unlock()
	sort.Strings(refs)
	out := make([]*Instance, 0, len(refs))
	for _, ref := range refs {
		out = append(out, t.Get(ref))
	}
	return out
}
