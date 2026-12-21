// Package platform boots the pieces together the way a Bywork deployment
// would: one node type registry (with the generic external_process node
// registered once), one plugin registry, endpoints, the capability router,
// the process tracker, confirmation tokens and the workflow runner.
package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"bywork.internal/pluginruntime/contract"
	"bywork.internal/pluginruntime/nodetypes"
	"bywork.internal/pluginruntime/process"
	"bywork.internal/pluginruntime/registry"
	"bywork.internal/pluginruntime/runtime"
)

// Clock is a settable clock for tests and demos.
type Clock struct{ T time.Time }

func (c *Clock) Now() time.Time          { return c.T }
func (c *Clock) Advance(d time.Duration) { c.T = c.T.Add(d) }

type Platform struct {
	Clock   *Clock
	Nodes   *nodetypes.Registry
	Reg     *registry.Registry
	Ep      *runtime.Endpoints
	Router  *runtime.Router
	Tokens  *process.Tokens
	Tracker *process.Tracker
	Engine  *runtime.Engine
	// AppealStatus backs the platform's built-in appeal.get_status capability.
	AppealStatus map[string]string
}

// BuiltinCapabilities are the platform's own skills (level 2 reuses them).
func BuiltinCapabilities() []contract.Capability {
	return []contract.Capability{{
		Name:        "appeal.get_status",
		Description: "查询风控工单当前状态（平台内置 skill）",
		InputSchema: json.RawMessage(`{"type":"object","required":["appeal_id"],"properties":{"appeal_id":{"type":"string"}}}`),
		SideEffect:  contract.SideEffectRead,
		CallableBy:  []contract.Caller{contract.CallerWorkflow, contract.CallerAgent},
		Endpoint:    "builtin:",
	}}
}

// New boots a platform. Nothing about any business is known at this point.
func New(start time.Time) (*Platform, error) {
	p := &Platform{Clock: &Clock{T: start}, AppealStatus: map[string]string{}}
	p.Nodes = nodetypes.NewRegistry()
	if err := p.Nodes.Register(nodetypes.ExternalProcess()); err != nil {
		return nil, err
	}
	p.Ep = runtime.NewEndpoints()
	p.Ep.AddBuiltin("appeal.get_status", func(_ context.Context, in json.RawMessage) (json.RawMessage, error) {
		var x struct {
			AppealID string `json:"appeal_id"`
		}
		if err := json.Unmarshal(in, &x); err != nil {
			return nil, err
		}
		st, ok := p.AppealStatus[x.AppealID]
		if !ok {
			return nil, fmt.Errorf("unknown appeal %s", x.AppealID)
		}
		return json.Marshal(map[string]string{"appeal_id": x.AppealID, "appeal_status": st})
	})
	p.Reg = registry.New(p.Nodes, p.Ep, BuiltinCapabilities())
	p.Router = &runtime.Router{Reg: p.Reg, Ep: p.Ep}
	p.Tokens = process.NewTokens(p.Clock.Now)
	p.Tracker = process.NewTracker(runtime.Gate{Reg: p.Reg, Ep: p.Ep}, p.Tokens, p.Clock.Now)
	p.Engine = runtime.NewEngine(p.Reg, p.Nodes, p.Router, p.Tracker, p.Clock.Now)
	return p, nil
}

// Install runs a manifest through submit, approval and publish, the path a
// plugin takes from a developer to a session. It returns the problems if the
// package is rejected.
func (p *Platform) Install(manifest []byte, author, approver string) (*registry.Version, registry.Diff, error) {
	v, err := p.Reg.Submit(manifest, author)
	if err != nil {
		return nil, registry.Diff{}, err
	}
	if v.State == registry.StateRejected {
		return v, registry.Diff{}, fmt.Errorf("rejected: %v", v.Problems)
	}
	if err := p.Reg.Approve(v.Manifest.Name, v.Manifest.Version, approver); err != nil {
		return v, registry.Diff{}, err
	}
	d, err := p.Reg.Publish(v.Manifest.Name, v.Manifest.Version)
	return v, d, err
}
