package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"bywork.internal/pluginruntime/contract"
	"bywork.internal/pluginruntime/process"
	"bywork.internal/pluginruntime/registry"
)

// Endpoints maps registered endpoint addresses to something that answers them.
// In production every address would be remote (MCP over HTTP, gRPC); tests
// register in-process adapters under "inproc:" names and real HTTP servers
// under http:// addresses. Nothing is loaded from a plugin package.
type Endpoints struct {
	mu       sync.RWMutex
	adapters map[string]contract.ProcessAdapter
	invokers map[string]contract.Invoker
	builtins map[string]func(ctx context.Context, input json.RawMessage) (json.RawMessage, error)
	HTTP     *http.Client
}

func NewEndpoints() *Endpoints {
	return &Endpoints{adapters: map[string]contract.ProcessAdapter{}, invokers: map[string]contract.Invoker{}, builtins: map[string]func(context.Context, json.RawMessage) (json.RawMessage, error){}, HTTP: http.DefaultClient}
}

func (e *Endpoints) AddAdapter(endpoint string, a contract.ProcessAdapter) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.adapters[endpoint] = a
}

func (e *Endpoints) AddInvoker(endpoint string, inv contract.Invoker) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.invokers[endpoint] = inv
}

func (e *Endpoints) AddBuiltin(name string, f func(context.Context, json.RawMessage) (json.RawMessage, error)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.builtins[name] = f
}

// Describe implements registry.ProcessDirectory.
func (e *Endpoints) Describe(ref registry.ProcessRef) (contract.ProcessDescriptor, error) {
	e.mu.RLock()
	a, ok := e.adapters[ref.Endpoint]
	e.mu.RUnlock()
	if !ok {
		return contract.ProcessDescriptor{}, fmt.Errorf("no adapter answers at %s", ref.Endpoint)
	}
	return a.Describe(), nil
}

// Gate gives the tracker adapters only for published process types.
type Gate struct {
	Reg *registry.Registry
	Ep  *Endpoints
}

var _ process.Adapters = Gate{}

func (g Gate) Adapter(processType string) (contract.ProcessAdapter, bool) {
	if _, ok := g.Reg.Process(processType); !ok {
		return nil, false
	}
	g.Ep.mu.RLock()
	defer g.Ep.mu.RUnlock()
	for _, a := range g.Ep.adapters {
		if a.Describe().Type == processType {
			return a, true
		}
	}
	return nil, false
}

// Router is the single exit for capability calls. It enforces who may call
// what: the agent may only call tools in its session's activation (read and
// draft tools that an admin has turned on), workflows only capabilities that
// allow workflow, and so on.
type Router struct {
	Reg *registry.Registry
	Ep  *Endpoints
	Log []CallRecord
	mu  sync.Mutex
}

type CallRecord struct {
	Caller     contract.Caller
	Capability string
	Actor      string
	Allowed    bool
	Reason     string
}

var ErrDenied = errors.New("runtime: capability call denied")

// Call invokes a capability for a caller. act must be non-nil for the agent.
func (r *Router) Call(ctx context.Context, caller contract.Caller, act *registry.Activation, name string, input json.RawMessage, idemKey string, actor contract.Actor) (json.RawMessage, error) {
	c, ok := r.Reg.Capability(name)
	deny := func(why string) (json.RawMessage, error) {
		r.record(CallRecord{caller, name, actor.ID, false, why})
		return nil, fmt.Errorf("%w: %s", ErrDenied, why)
	}
	switch {
	case !ok:
		return deny("not registered, not published or not turned on")
	case !c.Allows(caller):
		return deny(fmt.Sprintf("%s is not callable by %s", name, caller))
	case caller == contract.CallerAgent && (act == nil || !act.HasAgentTool(name)):
		return deny("not in this session's agent tools")
	}
	r.record(CallRecord{caller, name, actor.ID, true, ""})
	switch {
	case strings.HasPrefix(c.Endpoint, "builtin:"):
		r.Ep.mu.RLock()
		f, ok := r.Ep.builtins[name]
		r.Ep.mu.RUnlock()
		if !ok {
			return nil, fmt.Errorf("runtime: builtin %s missing", name)
		}
		return f(ctx, input)
	case strings.HasPrefix(c.Endpoint, "http://"), strings.HasPrefix(c.Endpoint, "https://"):
		return r.callHTTP(ctx, c.Endpoint, name, input, idemKey, actor)
	default:
		r.Ep.mu.RLock()
		inv, ok := r.Ep.invokers[c.Endpoint]
		r.Ep.mu.RUnlock()
		if !ok {
			return nil, fmt.Errorf("runtime: nothing answers at %s", c.Endpoint)
		}
		return inv.Invoke(ctx, name, input, idemKey, actor)
	}
}

func (r *Router) callHTTP(ctx context.Context, url, name string, input json.RawMessage, idemKey string, actor contract.Actor) (json.RawMessage, error) {
	body, _ := json.Marshal(map[string]any{"capability": name, "input": input, "idempotency_key": idemKey, "actor": actor})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idemKey)
	resp, err := r.Ep.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out struct {
		Output json.RawMessage `json:"output"`
		Error  string          `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("runtime: %s returned %s: %w", url, resp.Status, err)
	}
	if resp.StatusCode != http.StatusOK || out.Error != "" {
		return nil, fmt.Errorf("runtime: %s: %s %s", name, resp.Status, out.Error)
	}
	return out.Output, nil
}

func (r *Router) record(c CallRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Log = append(r.Log, c)
}
