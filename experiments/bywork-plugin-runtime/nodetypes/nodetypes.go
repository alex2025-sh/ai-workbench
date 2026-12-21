// Package nodetypes validates task type JSON in two stages.
//
// Stage 1 is structural. A task type that only uses the platform's built-in
// node types is checked by ai-workbench's own validator against the original,
// unmodified task_type.schema.json. Node types added later are registered here
// with their own config schema; the registry composes them into a derived
// schema at runtime, so the file itself never changes (the same idea as a
// Kubernetes CRD registering a schema per resource kind).
//
// Stage 2 is semantic: ids, ports, edges, cycles, and references to
// capabilities and processes that must exist in the plugin registry.
package nodetypes

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"

	apischema "github.com/alex2025-sh/ai-workbench/api/schema"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"bywork.internal/pluginruntime/contract"
)

// Problem is one validation finding. Path uses ids, not array indexes.
type Problem struct {
	Code    string `json:"code"`
	Path    string `json:"path"`
	Message string `json:"message"`
}

func (p Problem) String() string { return p.Code + " " + p.Path + ": " + p.Message }

// Node and Edge mirror the parts of the task type DSL the compiler needs.
type Node struct {
	ID     string          `json:"id"`
	Type   string          `json:"type"`
	Config json.RawMessage `json:"config"`
}

type Edge struct {
	ID   string `json:"id"`
	From string `json:"from"`
	Port string `json:"port"`
	To   string `json:"to"`
	Kind string `json:"kind"`
}

// TaskType is the subset of a task type JSON the platform reads here.
type TaskType struct {
	Key      string `json:"key"`
	Name     string `json:"name"`
	Workflow struct {
		Nodes []Node `json:"nodes"`
		Edges []Edge `json:"edges"`
	} `json:"workflow"`
}

// Refs answers whether referenced things exist. The plugin registry implements it.
type Refs interface {
	Capability(name string) (contract.Capability, bool)
	Process(processType string) (contract.ProcessDescriptor, bool)
}

// Def is a node type added after the original schema was written.
type Def struct {
	Type         string
	Title        string
	ConfigSchema json.RawMessage
	// Ports returns the output ports for a given config, and which of them may stay unconnected.
	Ports func(config json.RawMessage) (ports []string, optional map[string]bool, err error)
	// Check validates references in the config.
	Check func(n Node, refs Refs) []Problem
}

// Registry holds node types beyond the built-in ones.
type Registry struct {
	mu      sync.RWMutex
	defs    map[string]Def
	schema  *jsonschema.Schema // composed; nil until first use after a change
	builtin map[string]bool
}

var builtinTypes = []string{"trigger", "condition", "merge", "timer", "human_choice", "skill_call", "llm", "lark_card", "send_email", "emit_event", "end"}

// NewRegistry returns a registry that knows the built-in node types.
func NewRegistry() *Registry {
	r := &Registry{defs: map[string]Def{}, builtin: map[string]bool{}}
	for _, t := range builtinTypes {
		r.builtin[t] = true
	}
	return r
}

var typeName = regexp.MustCompile(`^[a-z][a-z0-9_]{1,63}$`)

// Register adds a node type. Built-in names cannot be overridden.
func (r *Registry) Register(d Def) error {
	if !typeName.MatchString(d.Type) {
		return fmt.Errorf("nodetypes: bad type name %q", d.Type)
	}
	if r.builtin[d.Type] {
		return fmt.Errorf("nodetypes: %q is built in", d.Type)
	}
	if _, err := compileDoc("mem://nodetype/"+d.Type, d.ConfigSchema); err != nil {
		return fmt.Errorf("nodetypes: %s config schema: %w", d.Type, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.defs[d.Type]; ok {
		return fmt.Errorf("nodetypes: %q already registered", d.Type)
	}
	r.defs[d.Type] = d
	r.schema = nil
	return nil
}

// Lookup returns a registered (non-built-in) node type.
func (r *Registry) Lookup(t string) (Def, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.defs[t]
	return d, ok
}

// Known reports whether t is built in or registered.
func (r *Registry) Known(t string) bool {
	if r.builtin[t] {
		return true
	}
	_, ok := r.Lookup(t)
	return ok
}

// OriginalSchema is ai-workbench's task_type.schema.json, byte for byte.
func OriginalSchema() []byte { return apischema.TaskTypeSchema() }

// ComposedSchema returns the original schema with registered node types added
// to node.type and one if/then per type for its config. With nothing
// registered it returns the original bytes unchanged.
func (r *Registry) ComposedSchema() ([]byte, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.composeLocked()
}

func (r *Registry) composeLocked() ([]byte, error) {
	orig := OriginalSchema()
	if len(r.defs) == 0 {
		return orig, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(orig, &doc); err != nil {
		return nil, err
	}
	defs, _ := doc["$defs"].(map[string]any)
	node, _ := defs["node"].(map[string]any)
	props, _ := node["properties"].(map[string]any)
	typ, _ := props["type"].(map[string]any)
	enum, _ := typ["enum"].([]any)
	allOf, _ := node["allOf"].([]any)
	if defs == nil || node == nil || typ == nil || enum == nil {
		return nil, fmt.Errorf("nodetypes: original schema no longer has $defs.node.properties.type.enum")
	}
	names := make([]string, 0, len(r.defs))
	for t := range r.defs {
		names = append(names, t)
	}
	sort.Strings(names)
	for _, t := range names {
		d := r.defs[t]
		var cfg any
		if err := json.Unmarshal(d.ConfigSchema, &cfg); err != nil {
			return nil, err
		}
		enum = append(enum, t)
		defs["config_x_"+t] = cfg
		allOf = append(allOf, map[string]any{
			"if":   map[string]any{"properties": map[string]any{"type": map[string]any{"const": t}}},
			"then": map[string]any{"required": []any{"config"}, "properties": map[string]any{"config": map[string]any{"$ref": "#/$defs/config_x_" + t}}},
		})
	}
	typ["enum"] = enum
	node["allOf"] = allOf
	doc["$id"] = "https://schemas.bywork.internal/task_type.composed.schema.json"
	return json.MarshalIndent(doc, "", "  ")
}

// Validate runs both stages and returns every problem found.
func (r *Registry) Validate(body []byte, refs Refs) []Problem {
	var tt TaskType
	if err := json.Unmarshal(body, &tt); err != nil {
		return []Problem{{Code: "invalid_json", Message: err.Error()}}
	}
	ps := r.structural(body, tt)
	if len(ps) > 0 {
		return ps
	}
	return append(ps, r.semantic(tt, refs)...)
}

// UsesOnlyBuiltins reports whether the task type needs nothing beyond the original schema.
func UsesOnlyBuiltins(tt TaskType) bool {
	for _, n := range tt.Workflow.Nodes {
		if !contains(builtinTypes, n.Type) {
			return false
		}
	}
	return true
}

func (r *Registry) structural(body []byte, tt TaskType) []Problem {
	if UsesOnlyBuiltins(tt) {
		vs, err := apischema.ValidateTaskType(body) // ai-workbench's own validator, original schema
		if err != nil {
			return []Problem{{Code: "schema_error", Message: err.Error()}}
		}
		return fromViolations(vs)
	}
	for _, n := range tt.Workflow.Nodes {
		if !r.Known(n.Type) {
			return []Problem{{Code: "unknown_node_type", Path: "workflow.nodes." + n.ID, Message: fmt.Sprintf("node type %q is neither built in nor registered", n.Type)}}
		}
	}
	s, err := r.composed()
	if err != nil {
		return []Problem{{Code: "schema_error", Message: err.Error()}}
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return []Problem{{Code: "invalid_json", Message: err.Error()}}
	}
	if err := s.Validate(inst); err != nil {
		return fromValidationError(err)
	}
	return nil
}

func (r *Registry) composed() (*jsonschema.Schema, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.schema != nil {
		return r.schema, nil
	}
	raw, err := r.composeLocked()
	if err != nil {
		return nil, err
	}
	s, err := compileDoc("https://schemas.bywork.internal/task_type.composed.schema.json", raw)
	if err != nil {
		return nil, err
	}
	r.schema = s
	return s, nil
}

// Ports returns the output ports of a node and which may stay unconnected.
func (r *Registry) Ports(n Node) ([]string, map[string]bool, error) {
	switch n.Type {
	case "trigger", "merge", "timer":
		return []string{"next"}, nil, nil
	case "end":
		return nil, nil, nil
	case "skill_call", "llm", "lark_card", "send_email", "emit_event":
		return []string{"next", "error"}, map[string]bool{"error": true}, nil
	case "condition":
		var c struct {
			Branches []struct {
				Port string `json:"port"`
			} `json:"branches"`
		}
		_ = json.Unmarshal(n.Config, &c)
		ports := []string{}
		for _, b := range c.Branches {
			ports = append(ports, b.Port)
		}
		return append(ports, "default"), nil, nil
	case "human_choice":
		var c struct {
			Options []struct {
				Key    string `json:"key"`
				Snooze string `json:"snooze"`
			} `json:"options"`
			Timeout string `json:"timeout"`
		}
		_ = json.Unmarshal(n.Config, &c)
		var ports []string
		for _, o := range c.Options {
			if o.Snooze == "" {
				ports = append(ports, o.Key)
			}
		}
		if c.Timeout != "" {
			ports = append(ports, "timeout")
		}
		return ports, nil, nil
	}
	if d, ok := r.Lookup(n.Type); ok {
		return d.Ports(n.Config)
	}
	return nil, nil, fmt.Errorf("unknown node type %q", n.Type)
}

func (r *Registry) semantic(tt TaskType, refs Refs) []Problem {
	var ps []Problem
	nodes := map[string]Node{}
	triggers := 0
	for _, n := range tt.Workflow.Nodes {
		if _, dup := nodes[n.ID]; dup {
			ps = append(ps, Problem{"duplicate_node", "workflow.nodes." + n.ID, "node id used twice"})
		}
		nodes[n.ID] = n
		if n.Type == "trigger" {
			triggers++
		}
	}
	if triggers != 1 {
		ps = append(ps, Problem{"trigger_count", "workflow.nodes", fmt.Sprintf("need exactly one trigger, found %d", triggers)})
	}
	wired := map[string]bool{}
	adj := map[string][]string{}
	for _, e := range tt.Workflow.Edges {
		from, ok1 := nodes[e.From]
		_, ok2 := nodes[e.To]
		if !ok1 || !ok2 {
			ps = append(ps, Problem{"unknown_node", "workflow.edges." + e.ID, "edge points at a node that does not exist"})
			continue
		}
		ports, _, err := r.Ports(from)
		if err != nil {
			ps = append(ps, Problem{"bad_node", "workflow.nodes." + from.ID, err.Error()})
			continue
		}
		if !contains(ports, e.Port) {
			ps = append(ps, Problem{"unknown_port", "workflow.edges." + e.ID + ".port", fmt.Sprintf("node %q (%s) has no port %q, ports: %s", from.ID, from.Type, e.Port, strings.Join(ports, ", "))})
			continue
		}
		wired[e.From+"."+e.Port] = true
		if e.Kind != "rework" {
			adj[e.From] = append(adj[e.From], e.To)
		}
	}
	for _, n := range tt.Workflow.Nodes {
		ports, optional, err := r.Ports(n)
		if err != nil {
			continue
		}
		for _, p := range ports {
			if !wired[n.ID+"."+p] && !optional[p] {
				ps = append(ps, Problem{"unwired_port", "workflow.nodes." + n.ID, fmt.Sprintf("port %q has no edge", p)})
			}
		}
		ps = append(ps, r.checkRefs(n, refs)...)
	}
	if cyc := findCycle(tt.Workflow.Nodes, adj); cyc != "" {
		ps = append(ps, Problem{"cycle", "workflow.nodes." + cyc, "normal edges must not form a cycle; use a rework edge"})
	}
	return ps
}

func (r *Registry) checkRefs(n Node, refs Refs) []Problem {
	if refs == nil {
		return nil
	}
	switch n.Type {
	case "skill_call":
		var c struct {
			Skill string `json:"skill"`
		}
		_ = json.Unmarshal(n.Config, &c)
		cp, ok := refs.Capability(c.Skill)
		if !ok {
			return []Problem{{"unknown_capability", "workflow.nodes." + n.ID + ".config.skill", fmt.Sprintf("capability %q is not registered or not published", c.Skill)}}
		}
		if !cp.Allows(contract.CallerWorkflow) {
			return []Problem{{"capability_not_for_workflow", "workflow.nodes." + n.ID + ".config.skill", fmt.Sprintf("capability %q is not callable by workflow", c.Skill)}}
		}
	}
	if d, ok := r.Lookup(n.Type); ok && d.Check != nil {
		return d.Check(n, refs)
	}
	return nil
}

func findCycle(nodes []Node, adj map[string][]string) string {
	const (
		white = iota
		grey
		black
	)
	color := map[string]int{}
	var visit func(string) string
	visit = func(u string) string {
		color[u] = grey
		for _, v := range adj[u] {
			if color[v] == grey {
				return v
			}
			if color[v] == white {
				if c := visit(v); c != "" {
					return c
				}
			}
		}
		color[u] = black
		return ""
	}
	for _, n := range nodes {
		if color[n.ID] == white {
			if c := visit(n.ID); c != "" {
				return c
			}
		}
	}
	return ""
}

func fromViolations(vs []apischema.Violation) []Problem {
	var ps []Problem
	for _, v := range vs {
		ps = append(ps, Problem{Code: "schema", Path: strings.Join(v.Location, "."), Message: v.Message})
	}
	return ps
}

func fromValidationError(err error) []Problem {
	ve, ok := err.(*jsonschema.ValidationError)
	if !ok {
		return []Problem{{Code: "schema", Message: err.Error()}}
	}
	var ps []Problem
	var walk func(e *jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) == 0 {
			ps = append(ps, Problem{Code: "schema", Path: strings.Join(e.InstanceLocation, "."), Message: e.Error()})
			return
		}
		for _, c := range e.Causes {
			walk(c)
		}
	}
	walk(ve)
	return ps
}

func compileDoc(id string, raw []byte) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	if err := c.AddResource(id, doc); err != nil {
		return nil, err
	}
	return c.Compile(id)
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
