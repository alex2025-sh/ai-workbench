// Package runtime wires the registry, the capability router, the process
// tracker and a minimal workflow runner. The runner exists to prove the
// contracts end to end; ai-workbench's engine (pessimistic locks, xxl-job,
// dry runs) is the real one, and the external_process node would be added to
// it as one more executor.
package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/expr-lang/expr"

	"bywork.internal/pluginruntime/contract"
	"bywork.internal/pluginruntime/nodetypes"
	"bywork.internal/pluginruntime/process"
	"bywork.internal/pluginruntime/registry"
)

// Run is one workflow run of a task type.
type Run struct {
	ID         string            `json:"id"`
	TaskType   string            `json:"task_type"`
	TaskID     string            `json:"task_id"`
	Payload    map[string]any    `json:"payload"`
	Outputs    map[string]any    `json:"outputs"`
	Status     string            `json:"status"` // running | completed | failed
	Resolution string            `json:"resolution,omitempty"`
	Trail      []string          `json:"trail"` // node:port in execution order
	Waiting    map[string]string `json:"waiting"`
	timers     map[string]time.Time
	tt         nodetypes.TaskType
	nodes      map[string]nodetypes.Node
	done       map[string]bool
}

// Notification is a card the run would send (lark_card, send_email, emit_event).
type Notification struct {
	RunID, Node, Type string
	View              json.RawMessage
}

type step struct {
	run    *Run
	node   string
	port   string
	output any
}

// Engine runs task types published in the registry.
type Engine struct {
	Reg     *registry.Registry
	Nodes   *nodetypes.Registry
	Router  *Router
	Tracker *process.Tracker
	Now     func() time.Time

	Runs          map[string]*Run
	Notifications []Notification
	seq           int
	byRef         map[string][2]string // process ref -> run, node
	ingested      map[string]bool
	queue         []step
	draining      bool
}

func NewEngine(reg *registry.Registry, nt *nodetypes.Registry, router *Router, tr *process.Tracker, now func() time.Time) *Engine {
	e := &Engine{Reg: reg, Nodes: nt, Router: router, Tracker: tr, Now: now, Runs: map[string]*Run{}, byRef: map[string][2]string{}, ingested: map[string]bool{}}
	tr.OnChange(e.onInstance)
	return e
}

// Start begins a run of a published task type.
func (e *Engine) Start(ctx context.Context, taskTypeKey, taskID string, payload map[string]any) (*Run, error) {
	raw, ok := e.Reg.TaskType(taskTypeKey)
	if !ok {
		return nil, fmt.Errorf("runtime: task type %q is not published", taskTypeKey)
	}
	if ps := e.Nodes.Validate(raw, e.Reg); len(ps) > 0 {
		return nil, fmt.Errorf("runtime: task type %q no longer validates: %v", taskTypeKey, ps)
	}
	var tt nodetypes.TaskType
	_ = json.Unmarshal(raw, &tt)
	e.seq++
	r := &Run{ID: fmt.Sprintf("run-%d", e.seq), TaskType: taskTypeKey, TaskID: taskID, Payload: payload, Outputs: map[string]any{}, Status: "running", Waiting: map[string]string{}, timers: map[string]time.Time{}, tt: tt, nodes: map[string]nodetypes.Node{}, done: map[string]bool{}}
	for _, n := range tt.Workflow.Nodes {
		r.nodes[n.ID] = n
	}
	e.Runs[r.ID] = r
	for _, n := range tt.Workflow.Nodes {
		if n.Type == "trigger" {
			e.enqueue(ctx, step{run: r, node: n.ID, port: "next"})
		}
	}
	return r, nil
}

// Ingest routes an event envelope (contract 1) to task types whose api or
// kafka source names its event type, applies filter and mapping, and starts runs.
func (e *Engine) Ingest(ctx context.Context, env contract.EventEnvelope) ([]*Run, error) {
	var record map[string]any
	if err := json.Unmarshal(env.Data, &record); err != nil {
		return nil, err
	}
	var runs []*Run
	for _, raw := range e.Reg.TaskTypesForEvent(env.EventType) {
		var tt struct {
			Key     string `json:"key"`
			Sources []struct {
				Kind      string            `json:"kind"`
				EventType string            `json:"event_type"`
				Filter    string            `json:"filter"`
				Mapping   map[string]string `json:"mapping"`
			} `json:"sources"`
		}
		_ = json.Unmarshal(raw, &tt)
		key := tt.Key + "|" + env.EventID
		if e.ingested[key] {
			continue // the same envelope delivered twice
		}
		for _, s := range tt.Sources {
			if s.EventType != env.EventType {
				continue
			}
			envr := map[string]any{"record": record}
			if s.Filter != "" {
				ok, err := evalBool(s.Filter, envr)
				if err != nil || !ok {
					continue
				}
			}
			payload := map[string]any{}
			for field, ex := range s.Mapping {
				v, err := expr.Eval(ex, envr)
				if err != nil {
					return nil, fmt.Errorf("runtime: mapping %s.%s: %w", tt.Key, field, err)
				}
				payload[field] = v
			}
			e.ingested[key] = true
			taskID, _ := payload["task_id"].(string)
			if taskID == "" {
				taskID = env.EventID
			}
			r, err := e.Start(ctx, tt.Key, taskID, payload)
			if err != nil {
				return nil, err
			}
			runs = append(runs, r)
			break
		}
	}
	return runs, nil
}

// Decide answers a human_choice node.
func (e *Engine) Decide(ctx context.Context, runID, nodeID, option string) error {
	r := e.Runs[runID]
	if r == nil || r.Waiting[nodeID] != "human_choice" {
		return fmt.Errorf("runtime: %s/%s is not waiting for a choice", runID, nodeID)
	}
	delete(r.Waiting, nodeID)
	e.enqueue(ctx, step{run: r, node: nodeID, port: option, output: map[string]any{"option": option}})
	return nil
}

// Tick fires timers that are due.
func (e *Engine) Tick(ctx context.Context) {
	now := e.Now()
	for _, r := range e.Runs {
		for id, due := range r.timers {
			if !now.Before(due) {
				delete(r.timers, id)
				delete(r.Waiting, id)
				e.enqueue(ctx, step{run: r, node: id, port: "next"})
			}
		}
	}
}

func (e *Engine) enqueue(ctx context.Context, s step) {
	e.queue = append(e.queue, s)
	if e.draining {
		return // a callback arrived while a step runs; the outer loop picks it up
	}
	e.draining = true
	defer func() { e.draining = false }()
	for len(e.queue) > 0 {
		s := e.queue[0]
		e.queue = e.queue[1:]
		e.complete(ctx, s)
	}
}

// complete records a node's result and runs every node wired to its port.
func (e *Engine) complete(ctx context.Context, s step) {
	r := s.run
	if r.done[s.node] || r.Status != "running" {
		return
	}
	r.done[s.node] = true
	if s.output != nil {
		r.Outputs[s.node] = s.output
	}
	r.Trail = append(r.Trail, s.node+":"+s.port)
	for _, edge := range r.tt.Workflow.Edges {
		if edge.From == s.node && edge.Port == s.port && edge.Kind != "rework" {
			e.exec(ctx, r, r.nodes[edge.To])
		}
	}
	if s.port == "error" && !hasEdge(r, s.node, "error") {
		r.Status = "failed"
	}
}

func (e *Engine) exec(ctx context.Context, r *Run, n nodetypes.Node) {
	env := e.env(r)
	next := func(port string, out any) {
		e.queue = append(e.queue, step{run: r, node: n.ID, port: port, output: out})
	}
	switch n.Type {
	case "trigger", "merge":
		next("next", nil)
	case "end":
		var c struct {
			Resolution string `json:"resolution"`
		}
		_ = json.Unmarshal(n.Config, &c)
		r.Trail = append(r.Trail, n.ID)
		r.done[n.ID] = true
		r.Status, r.Resolution = "completed", c.Resolution
	case "condition":
		var c struct {
			Branches []struct{ Port, When string } `json:"branches"`
		}
		_ = json.Unmarshal(n.Config, &c)
		port := "default"
		for _, b := range c.Branches {
			if ok, err := evalBool(b.When, env); err == nil && ok {
				port = b.Port
				break
			}
		}
		next(port, map[string]any{"port": port})
	case "skill_call":
		var c struct {
			Skill string            `json:"skill"`
			Input map[string]string `json:"input"`
		}
		_ = json.Unmarshal(n.Config, &c)
		in, err := renderMap(c.Input, env)
		if err == nil {
			var out json.RawMessage
			out, err = e.Router.Call(ctx, contract.CallerWorkflow, nil, c.Skill, in, fmt.Sprintf("%s:%s:0", r.ID, n.ID), contract.Actor{ID: "workflow", Kind: "system"})
			if err == nil {
				var v any
				_ = json.Unmarshal(out, &v)
				next("next", v)
				return
			}
		}
		next("error", map[string]any{"error": err.Error()})
	case "lark_card", "send_email", "emit_event":
		e.Notifications = append(e.Notifications, Notification{RunID: r.ID, Node: n.ID, Type: n.Type, View: n.Config})
		next("next", map[string]any{"sent": true})
	case "timer":
		var c struct {
			After string `json:"after"`
		}
		_ = json.Unmarshal(n.Config, &c)
		r.timers[n.ID] = e.Now().Add(parseDuration(c.After))
		r.Waiting[n.ID] = "timer"
	case "human_choice":
		r.Waiting[n.ID] = "human_choice"
	case "external_process":
		e.execExternal(ctx, r, n, env)
	default:
		r.Status = "failed"
		r.Trail = append(r.Trail, n.ID+":unknown_type")
	}
}

func (e *Engine) execExternal(ctx context.Context, r *Run, n nodetypes.Node, env map[string]any) {
	var c struct {
		Process   string            `json:"process"`
		Input     map[string]string `json:"input"`
		ConfirmBy string            `json:"confirm_by"`
	}
	_ = json.Unmarshal(n.Config, &c)
	in, err := renderMap(c.Input, env)
	if err != nil {
		e.queue = append(e.queue, step{run: r, node: n.ID, port: "failed", output: map[string]any{"error": err.Error()}})
		return
	}
	d, _ := e.Reg.Process(c.Process)
	r.Waiting[n.ID] = "external_process"
	if d.StartRequiresHuman {
		v, err := expr.Eval(c.ConfirmBy, env)
		assignee, _ := v.(string)
		if err != nil || assignee == "" {
			e.queue = append(e.queue, step{run: r, node: n.ID, port: "failed", output: map[string]any{"error": "confirm_by did not resolve to a person"}})
			return
		}
		_, err = e.Tracker.NewStartConfirmation(c.Process, r.TaskID, assignee, in, func(inst *process.Instance) {
			e.bind(ctx, inst, r.ID, n.ID)
		})
		if err != nil {
			e.queue = append(e.queue, step{run: r, node: n.ID, port: "failed", output: map[string]any{"error": err.Error()}})
		}
		return
	}
	inst, err := e.Tracker.StartFromWorkflow(ctx, c.Process, r.TaskID, in, fmt.Sprintf("%s:%s:0", r.ID, n.ID))
	if err != nil {
		e.queue = append(e.queue, step{run: r, node: n.ID, port: "failed", output: map[string]any{"error": err.Error()}})
		return
	}
	e.bind(ctx, inst, r.ID, n.ID)
}

// bind links a process instance to the node waiting for it. The instance may
// already be finished (a direct dispatch completes inside start).
func (e *Engine) bind(ctx context.Context, inst *process.Instance, runID, nodeID string) {
	e.byRef[inst.Ref] = [2]string{runID, nodeID}
	e.onInstance(inst)
}

func (e *Engine) onInstance(inst *process.Instance) {
	rn, ok := e.byRef[inst.Ref]
	if !ok || !inst.State.Terminal() {
		return
	}
	r := e.Runs[rn[0]]
	if r == nil || r.Waiting[rn[1]] != "external_process" {
		return
	}
	delete(r.Waiting, rn[1])
	port := map[contract.ProcessState]string{contract.StateSucceeded: "succeeded", contract.StateFailed: "failed", contract.StateCancelled: "cancelled"}[inst.State]
	var outs any
	_ = json.Unmarshal(inst.Outputs, &outs)
	e.enqueue(context.Background(), step{run: r, node: rn[1], port: port, output: map[string]any{"ref": inst.Ref, "state": inst.State, "reason": inst.Reason, "outputs": outs}})
}

func (e *Engine) env(r *Run) map[string]any {
	nodes := map[string]any{}
	for id, o := range r.Outputs {
		nodes[id] = map[string]any{"output": o}
	}
	return map[string]any{"payload": r.Payload, "nodes": nodes, "task": map[string]any{"id": r.TaskID}}
}

var tmpl = regexp.MustCompile(`\{\{\s*(.+?)\s*\}\}`)

func render(s string, env map[string]any) (any, error) {
	if m := tmpl.FindStringSubmatch(s); m != nil && m[0] == strings.TrimSpace(s) {
		return expr.Eval(m[1], env) // a single expression keeps its type
	}
	var firstErr error
	out := tmpl.ReplaceAllStringFunc(s, func(x string) string {
		v, err := expr.Eval(tmpl.FindStringSubmatch(x)[1], env)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		return fmt.Sprint(v)
	})
	return out, firstErr
}

func renderMap(m map[string]string, env map[string]any) (json.RawMessage, error) {
	out := map[string]any{}
	for k, s := range m {
		v, err := render(s, env)
		if err != nil {
			return nil, fmt.Errorf("render %s: %w", k, err)
		}
		out[k] = v
	}
	return json.Marshal(out)
}

func evalBool(ex string, env map[string]any) (bool, error) {
	v, err := expr.Eval(ex, env)
	if err != nil {
		return false, err
	}
	b, _ := v.(bool)
	return b, nil
}

func parseDuration(s string) time.Duration {
	if strings.HasSuffix(s, "d") {
		var n int
		fmt.Sscanf(s, "%dd", &n)
		return time.Duration(n) * 24 * time.Hour
	}
	d, _ := time.ParseDuration(s)
	return d
}

func hasEdge(r *Run, from, port string) bool {
	for _, e := range r.tt.Workflow.Edges {
		if e.From == from && e.Port == port {
			return true
		}
	}
	return false
}
