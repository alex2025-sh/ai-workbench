// Package contract defines the only four things the Bywork platform and a
// business system agree on: event envelopes, capabilities, the external
// process adapter, and forms. The platform never reads a business database and
// never imports business code; everything crosses one of these contracts.
package contract

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ---------- 1. Event envelope (business -> platform, Kafka or API push) ----------

// EventEnvelope is the platform-defined message format. Producers follow it;
// the platform routes by EventType to task types (inversion of control).
type EventEnvelope struct {
	EventType  string          `json:"event_type"`
	EventID    string          `json:"event_id"`
	Source     string          `json:"source"`
	OccurredAt time.Time       `json:"occurred_at"`
	Data       json.RawMessage `json:"data"`
}

// ---------- 2. Capability (MCP tool or Skillhub skill) ----------

// SideEffect classifies what a capability does. It decides who may call it.
type SideEffect string

const (
	SideEffectRead  SideEffect = "read"  // no change anywhere
	SideEffectDraft SideEffect = "draft" // writes only a discardable draft
	SideEffectWrite SideEffect = "write" // changes business state or reaches others
)

// Caller is who triggers a capability call.
type Caller string

const (
	CallerAgent    Caller = "agent"    // the model, through the agent harness
	CallerWorkflow Caller = "workflow" // a workflow node
	CallerUI       Caller = "ui"       // a button a person presses in the shell
)

// Capability describes one callable ability with an input/output contract.
type Capability struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"input_schema"`
	OutputSchema json.RawMessage `json:"output_schema,omitempty"`
	SideEffect   SideEffect      `json:"side_effect"`
	CallableBy   []Caller        `json:"callable_by"`
	// Endpoint is where the platform reaches it (an MCP URL, an http URL, or
	// "builtin:" for platform skills). Nothing is loaded into the platform.
	Endpoint string `json:"endpoint"`
}

// CallableBy reports whether c may be called by caller.
func (c Capability) Allows(caller Caller) bool {
	for _, x := range c.CallableBy {
		if x == caller {
			return true
		}
	}
	return false
}

// Invoker calls a capability. Every call carries an idempotency key.
type Invoker interface {
	Invoke(ctx context.Context, name string, input json.RawMessage, idemKey string, actor Actor) (json.RawMessage, error)
}

// Actor is who a call is made for. Identity comes from the gateway (BSP).
type Actor struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"` // human | agent | system
	Permissions []string `json:"permissions,omitempty"`
}

// ---------- 3. External process adapter (complex flows stay in the business system) ----------

// ProcessState is the normalized state every business process maps to.
type ProcessState string

const (
	StateRunning      ProcessState = "running"
	StateWaitingHuman ProcessState = "waiting_human"
	StateSucceeded    ProcessState = "succeeded"
	StateFailed       ProcessState = "failed"
	StateCancelled    ProcessState = "cancelled"
)

// Terminal reports whether no further state change is expected.
func (s ProcessState) Terminal() bool {
	return s == StateSucceeded || s == StateFailed || s == StateCancelled
}

// Valid reports whether s is one of the normalized states.
func (s ProcessState) Valid() bool {
	switch s {
	case StateRunning, StateWaitingHuman, StateSucceeded, StateFailed, StateCancelled:
		return true
	}
	return false
}

// StageDef names a stage so the platform can draw progress without knowing
// the business state machine.
type StageDef struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// ProcessDescriptor is what an adapter declares at registration ("describe").
type ProcessDescriptor struct {
	Type   string     `json:"type"`
	Stages []StageDef `json:"stages"`
	// StartForm is the flat form a person fills before start. When
	// StartRequiresHuman is true the platform only starts the process from a
	// person's confirmed submit, never from the model or a bare workflow step.
	StartForm          json.RawMessage            `json:"start_form,omitempty"`
	StartRequiresHuman bool                       `json:"start_requires_human"`
	HumanForms         map[string]json.RawMessage `json:"human_forms,omitempty"`
	SupportsCancel     bool                       `json:"supports_cancel"`
}

// StartRequest asks the business system to start one process instance.
type StartRequest struct {
	ProcessType    string          `json:"process_type"`
	TaskID         string          `json:"task_id"`
	Input          json.RawMessage `json:"input"`
	IdempotencyKey string          `json:"idempotency_key"`
	Actor          Actor           `json:"actor"`
	TraceID        string          `json:"trace_id"`
}

// StatusEvent is a state report from the business system (pushed, or returned by GetStatus).
type StatusEvent struct {
	Ref     string          `json:"ref"`
	EventID string          `json:"event_id"`
	Seq     int64           `json:"seq"` // only moves forward; older events are ignored
	State   ProcessState    `json:"state"`
	Stage   string          `json:"stage"`
	Reason  string          `json:"reason,omitempty"`
	Outputs json.RawMessage `json:"outputs,omitempty"`
}

// HumanRequest asks the platform to collect a person's decision mid-process.
type HumanRequest struct {
	Ref        string          `json:"ref"`
	Key        string          `json:"key"` // which human form, e.g. "resubmit"
	Seq        int64           `json:"seq"`
	Assignee   string          `json:"assignee"`
	FormSchema json.RawMessage `json:"form_schema"`
	Prefill    json.RawMessage `json:"prefill,omitempty"`
	Reason     string          `json:"reason,omitempty"`
}

// HumanDecision is the person's answer, already verified by the platform.
type HumanDecision struct {
	Ref    string          `json:"ref"`
	Key    string          `json:"key"`
	Fields json.RawMessage `json:"fields"`
	Actor  Actor           `json:"actor"`
	// IdempotencyKey lets the business system ignore a repeated delivery.
	IdempotencyKey string `json:"idempotency_key"`
}

// ProcessAdapter is implemented by the business system (six operations:
// Describe, Start, status events via PlatformSink, GetStatus, RequestHuman via
// PlatformSink, Cancel). Transport can be MCP tasks or gRPC; semantics are fixed.
type ProcessAdapter interface {
	Describe() ProcessDescriptor
	Start(ctx context.Context, req StartRequest) (ref string, err error)
	GetStatus(ctx context.Context, ref string) (StatusEvent, error)
	SubmitHuman(ctx context.Context, d HumanDecision) error
	Cancel(ctx context.Context, ref, reason string) error
}

// PlatformSink is how the business system calls back into the platform.
type PlatformSink interface {
	OnStatus(ctx context.Context, source string, ev StatusEvent) error
	OnHumanRequest(ctx context.Context, source string, req HumanRequest) error
}

// ErrCancelUnsupported is returned by adapters whose process cannot be stopped.
var ErrCancelUnsupported = errors.New("contract: cancel not supported by this process")
