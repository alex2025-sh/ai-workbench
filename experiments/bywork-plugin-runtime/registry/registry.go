// Package registry is the plugin registry: it validates a plugin package,
// takes it through review and approval, freezes a published version, records
// where each plugin is turned on, and decides per session which plugins are
// active and which tools the model may see.
//
// "Dynamic loading" here means registering a remote endpoint and a manifest.
// Publishing a new version needs no rebuild and no restart, and no plugin code
// runs inside the platform.
package registry

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"bywork.internal/pluginruntime/contract"
	"bywork.internal/pluginruntime/nodetypes"
)

type Problem = nodetypes.Problem

func prob(code, path, msg string) Problem { return Problem{Code: code, Path: path, Message: msg} }

// State of a plugin version.
type State string

const (
	StateRejected  State = "rejected"
	StateDraft     State = "draft"
	StateApproved  State = "approved"
	StatePublished State = "published"
	StateRetired   State = "retired"
)

// Version is one submitted version of a plugin.
type Version struct {
	Manifest Manifest
	State    State
	Author   string
	Approver string
	Problems []Problem
	// ToolEnabled is the frozen tool list of a published version and whether
	// an admin has turned each tool on. Tools new in this version start off.
	ToolEnabled map[string]bool
	Processes   map[string]contract.ProcessDescriptor
}

type plugin struct {
	versions  map[string]*Version
	current   string   // published version sessions get
	published []string // publish order, for rollback
}

// ScopeKind is where a plugin is turned on.
type ScopeKind string

const (
	ScopeOrg       ScopeKind = "org"
	ScopeWorkspace ScopeKind = "workspace"
	ScopeUser      ScopeKind = "user"
)

type Scope struct {
	Kind ScopeKind
	ID   string
}

// Session is what activation is decided from.
type Session struct {
	Org, Workspace, User string
	TaskType             string // the task the conversation is about, if any
	Entry                string // chat | task_panel | task_action
}

// ActivePlugin is a plugin active in a session, pinned to one version.
type ActivePlugin struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Level   int    `json:"level"`
	Forced  bool   `json:"forced"` // bound to the session's task type
}

// Activation is a value: later publishes do not change it, so a session keeps
// the versions it started with.
type Activation struct {
	Plugins    []ActivePlugin        `json:"plugins"`
	AgentTools []contract.Capability `json:"agent_tools"`
	UITools    []contract.Capability `json:"ui_tools"`
	Skills     []Skill               `json:"skills"` // descriptions only; bodies load on use
	Processes  []string              `json:"processes"`
}

// HasAgentTool reports whether the model may call name in this session.
func (a Activation) HasAgentTool(name string) bool {
	for _, t := range a.AgentTools {
		if t.Name == name {
			return true
		}
	}
	return false
}

// ProcessDirectory fetches a process adapter's descriptor ("describe").
type ProcessDirectory interface {
	Describe(ref ProcessRef) (contract.ProcessDescriptor, error)
}

// Registry is safe for concurrent use.
type Registry struct {
	mu        sync.RWMutex
	nodeTypes *nodetypes.Registry
	dir       ProcessDirectory
	builtins  map[string]contract.Capability
	plugins   map[string]*plugin
	enabled   map[string]map[Scope]bool
}

// New returns a registry. builtins are the platform's own capabilities (level 2 uses them).
func New(nt *nodetypes.Registry, dir ProcessDirectory, builtins []contract.Capability) *Registry {
	r := &Registry{nodeTypes: nt, dir: dir, builtins: map[string]contract.Capability{}, plugins: map[string]*plugin{}, enabled: map[string]map[Scope]bool{}}
	for _, b := range builtins {
		r.builtins[b.Name] = b
	}
	return r
}

var taskTypeKey = regexp.MustCompile(`^[a-z][a-z0-9_]{1,63}$`)

// Submit validates a package and stores it as a draft (or rejected) version.
func (r *Registry) Submit(raw []byte, author string) (*Version, error) {
	m, ps := ParseManifest(raw)
	if len(ps) > 0 {
		return &Version{State: StateRejected, Author: author, Problems: ps}, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.plugins[m.Name]
	if p != nil {
		if _, dup := p.versions[m.Version]; dup {
			return nil, fmt.Errorf("registry: %s@%s already submitted", m.Name, m.Version)
		}
		if last := lastVersion(p); last != "" && !semverLess(last, m.Version) {
			return nil, fmt.Errorf("registry: %s@%s must be newer than %s", m.Name, m.Version, last)
		}
	}
	v := &Version{Manifest: m, Author: author, Processes: map[string]contract.ProcessDescriptor{}}
	v.Problems = r.check(v)
	if len(v.Problems) > 0 {
		v.State = StateRejected
	} else {
		v.State = StateDraft
	}
	if p == nil {
		p = &plugin{versions: map[string]*Version{}}
		r.plugins[m.Name] = p
	}
	p.versions[m.Version] = v
	return v, nil
}

func (r *Registry) check(v *Version) []Problem {
	m := v.Manifest
	var ps []Problem
	ns := m.Namespace()
	for _, k := range m.Bindings.TaskTypes {
		if !taskTypeKey.MatchString(k) {
			ps = append(ps, prob("bad_task_type_ref", "bindings.taskTypes", fmt.Sprintf("%q is not a task type key (lowercase letters, digits, underscore)", k)))
		}
	}
	for _, c := range m.Contributes.Capabilities {
		path := "contributes.capabilities." + c.Name
		if !strings.HasPrefix(c.Name, ns) {
			ps = append(ps, prob("namespace", path, fmt.Sprintf("capability names must start with %q", ns)))
		}
		if c.SideEffect == contract.SideEffectWrite && c.Allows(contract.CallerAgent) {
			ps = append(ps, prob("write_callable_by_agent", path, "a write capability cannot be callable by the agent; let a person trigger it from the UI or a workflow"))
		}
		if _, ok := r.builtins[c.Name]; ok {
			ps = append(ps, prob("shadows_builtin", path, "name is taken by a platform capability"))
		}
	}
	for _, pr := range m.Contributes.Processes {
		path := "contributes.processes." + pr.Type
		if !strings.HasPrefix(pr.Type, ns) {
			ps = append(ps, prob("namespace", path, fmt.Sprintf("process types must start with %q", ns)))
			continue
		}
		d, err := r.dir.Describe(pr)
		if err != nil {
			ps = append(ps, prob("describe_failed", path, err.Error()))
			continue
		}
		if d.Type != pr.Type {
			ps = append(ps, prob("describe_mismatch", path, fmt.Sprintf("adapter describes %q", d.Type)))
			continue
		}
		if d.StartRequiresHuman && len(d.StartForm) == 0 {
			ps = append(ps, prob("start_form_missing", path, "a process that starts from a person needs a start form"))
		}
		for key, f := range map[string]json.RawMessage{"start": d.StartForm} {
			if len(f) > 0 {
				if err := contract.ValidateFlatForm(f); err != nil {
					ps = append(ps, prob("form", path+".forms."+key, err.Error()))
				}
			}
		}
		for key, f := range d.HumanForms {
			if err := contract.ValidateFlatForm(f); err != nil {
				ps = append(ps, prob("form", path+".forms."+key, err.Error()))
			}
		}
		v.Processes[pr.Type] = d
	}
	for key, f := range m.Contributes.Forms {
		if err := contract.ValidateFlatForm(f); err != nil {
			ps = append(ps, prob("form", "contributes.forms."+key, err.Error()))
		}
	}
	refs := draftRefs{r: r, v: v}
	for i, tt := range m.Contributes.TaskTypes {
		for _, p := range r.nodeTypes.Validate(tt, refs) {
			p.Path = fmt.Sprintf("contributes.taskTypes[%d].%s", i, p.Path)
			ps = append(ps, p)
		}
	}
	return ps
}

// Approve records a reviewer's approval. The author cannot approve their own version.
func (r *Registry) Approve(name, version, approver string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, err := r.version(name, version)
	if err != nil {
		return err
	}
	if v.State != StateDraft {
		return fmt.Errorf("registry: %s@%s is %s, not draft", name, version, v.State)
	}
	if approver == v.Author {
		return errors.New("registry: the author cannot approve their own version")
	}
	v.Approver = approver
	v.State = StateApproved
	return nil
}

// Diff is what changed in the tool list compared with the previous published version.
type Diff struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Changed []string `json:"changed"`
}

// Publish freezes an approved version and makes it current. Tools that are
// new compared with the previous published version start off.
func (r *Registry) Publish(name, version string) (Diff, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, err := r.version(name, version)
	if err != nil {
		return Diff{}, err
	}
	if v.State != StateApproved {
		return Diff{}, fmt.Errorf("registry: %s@%s is %s, not approved", name, version, v.State)
	}
	p := r.plugins[name]
	var prev *Version
	if p.current != "" {
		prev = p.versions[p.current]
	}
	v.ToolEnabled = map[string]bool{}
	var d Diff
	old := map[string]contract.Capability{}
	if prev != nil {
		for _, c := range prev.Manifest.Contributes.Capabilities {
			old[c.Name] = c
		}
	}
	for _, c := range v.Manifest.Contributes.Capabilities {
		o, existed := old[c.Name]
		switch {
		case prev == nil:
			v.ToolEnabled[c.Name] = true // the whole first version was reviewed
		case !existed:
			v.ToolEnabled[c.Name] = false
			d.Added = append(d.Added, c.Name)
		default:
			v.ToolEnabled[c.Name] = prev.ToolEnabled[c.Name]
			if capHash(o) != capHash(c) {
				d.Changed = append(d.Changed, c.Name)
			}
		}
		delete(old, c.Name)
	}
	for n := range old {
		d.Removed = append(d.Removed, n)
	}
	sort.Strings(d.Added)
	sort.Strings(d.Removed)
	sort.Strings(d.Changed)
	v.State = StatePublished
	p.current = version
	p.published = append(p.published, version)
	return d, nil
}

// EnableTool lets an admin turn on a tool of a published version after review.
func (r *Registry) EnableTool(name, version, tool string, on bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, err := r.version(name, version)
	if err != nil {
		return err
	}
	if _, ok := v.ToolEnabled[tool]; !ok {
		return fmt.Errorf("registry: %s@%s has no tool %q", name, version, tool)
	}
	v.ToolEnabled[tool] = on
	return nil
}

// Rollback makes the previously published version current again.
func (r *Registry) Rollback(name string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.plugins[name]
	if p == nil || len(p.published) < 2 {
		return "", fmt.Errorf("registry: %s has no earlier published version", name)
	}
	bad := p.published[len(p.published)-1]
	p.versions[bad].State = StateRetired
	p.published = p.published[:len(p.published)-1]
	p.current = p.published[len(p.published)-1]
	return p.current, nil
}

// Enable turns a plugin on at a scope; Disable turns it off.
func (r *Registry) Enable(name string, s Scope)  { r.setEnabled(name, s, true) }
func (r *Registry) Disable(name string, s Scope) { r.setEnabled(name, s, false) }

func (r *Registry) setEnabled(name string, s Scope, on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.enabled[name] == nil {
		r.enabled[name] = map[Scope]bool{}
	}
	if on {
		r.enabled[name][s] = true
	} else {
		delete(r.enabled[name], s)
	}
}

// Activate decides which plugins are active for a session, pinned to their
// current versions, and which tools the model may see. A plugin bound to the
// session's task type is always active (forced); others need to be turned on
// at the org, workspace or user scope and to match the entry.
func (r *Registry) Activate(s Session) Activation {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.plugins))
	for n := range r.plugins {
		names = append(names, n)
	}
	sort.Strings(names)
	var a Activation
	for _, n := range names {
		p := r.plugins[n]
		if p.current == "" {
			continue
		}
		v := p.versions[p.current]
		m := v.Manifest
		forced := s.TaskType != "" && containsStr(m.Bindings.TaskTypes, s.TaskType)
		if !forced {
			on := r.enabled[n][Scope{ScopeOrg, s.Org}] || r.enabled[n][Scope{ScopeWorkspace, s.Workspace}] || r.enabled[n][Scope{ScopeUser, s.User}]
			if !on || (len(m.Bindings.Entries) > 0 && !containsStr(m.Bindings.Entries, s.Entry)) {
				continue
			}
		}
		a.Plugins = append(a.Plugins, ActivePlugin{Name: n, Version: p.current, Level: m.Level(), Forced: forced})
		for _, c := range m.Contributes.Capabilities {
			if !v.ToolEnabled[c.Name] {
				continue
			}
			if c.Allows(contract.CallerAgent) && c.SideEffect != contract.SideEffectWrite {
				a.AgentTools = append(a.AgentTools, c)
			}
			if c.Allows(contract.CallerUI) {
				a.UITools = append(a.UITools, c)
			}
		}
		for _, sk := range m.Contributes.Skills {
			a.Skills = append(a.Skills, Skill{Name: m.Namespace() + sk.Name, Description: sk.Description})
		}
		for _, pr := range m.Contributes.Processes {
			a.Processes = append(a.Processes, pr.Type)
		}
	}
	return a
}

// SkillBody loads a skill's full text, only when the model decides to use it.
func (r *Registry) SkillBody(a Activation, name string) (string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, ap := range a.Plugins {
		v := r.plugins[ap.Name].versions[ap.Version]
		for _, sk := range v.Manifest.Contributes.Skills {
			if v.Manifest.Namespace()+sk.Name == name {
				return sk.Body, nil
			}
		}
	}
	return "", fmt.Errorf("registry: skill %q is not active in this session", name)
}

// Capability resolves a capability among built-ins and current published,
// enabled tools. It implements nodetypes.Refs for the runtime.
func (r *Registry) Capability(name string) (contract.Capability, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.capabilityLocked(name)
}

func (r *Registry) capabilityLocked(name string) (contract.Capability, bool) {
	if b, ok := r.builtins[name]; ok {
		return b, true
	}
	for _, p := range r.plugins {
		if p.current == "" {
			continue
		}
		v := p.versions[p.current]
		for _, c := range v.Manifest.Contributes.Capabilities {
			if c.Name == name && v.ToolEnabled[c.Name] {
				return c, true
			}
		}
	}
	return contract.Capability{}, false
}

// Process resolves a published process descriptor.
func (r *Registry) Process(t string) (contract.ProcessDescriptor, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, p := range r.plugins {
		if p.current == "" {
			continue
		}
		if d, ok := p.versions[p.current].Processes[t]; ok {
			return d, true
		}
	}
	return contract.ProcessDescriptor{}, false
}

// TaskType returns a published task type JSON by key.
func (r *Registry) TaskType(key string) (json.RawMessage, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, p := range r.plugins {
		if p.current == "" {
			continue
		}
		for _, tt := range p.versions[p.current].Manifest.Contributes.TaskTypes {
			var k struct {
				Key string `json:"key"`
			}
			_ = json.Unmarshal(tt, &k)
			if k.Key == key {
				return tt, true
			}
		}
	}
	return nil, false
}

// TaskTypesForEvent routes an event envelope to the task types whose api or
// kafka source names its event type.
func (r *Registry) TaskTypesForEvent(eventType string) []json.RawMessage {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []json.RawMessage
	names := make([]string, 0, len(r.plugins))
	for n := range r.plugins {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := r.plugins[n]
		if p.current == "" {
			continue
		}
		for _, tt := range p.versions[p.current].Manifest.Contributes.TaskTypes {
			var t struct {
				Sources []struct {
					Kind      string `json:"kind"`
					EventType string `json:"event_type"`
				} `json:"sources"`
			}
			_ = json.Unmarshal(tt, &t)
			for _, s := range t.Sources {
				if (s.Kind == "api" || s.Kind == "kafka") && s.EventType == eventType {
					out = append(out, tt)
				}
			}
		}
	}
	return out
}

// Get returns a stored version.
func (r *Registry) Get(name, version string) (*Version, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.version(name, version)
}

// Current returns the published version sessions get.
func (r *Registry) Current(name string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if p := r.plugins[name]; p != nil {
		return p.current
	}
	return ""
}

func (r *Registry) version(name, version string) (*Version, error) {
	p := r.plugins[name]
	if p == nil || p.versions[version] == nil {
		return nil, fmt.Errorf("registry: %s@%s not found", name, version)
	}
	return p.versions[version], nil
}

// draftRefs lets a package's task types reference its own new capabilities and
// processes, plus everything already published.
type draftRefs struct {
	r *Registry
	v *Version
}

func (d draftRefs) Capability(name string) (contract.Capability, bool) {
	for _, c := range d.v.Manifest.Contributes.Capabilities {
		if c.Name == name {
			return c, true
		}
	}
	return d.r.capabilityLocked(name)
}

func (d draftRefs) Process(t string) (contract.ProcessDescriptor, bool) {
	if p, ok := d.v.Processes[t]; ok {
		return p, true
	}
	for _, p := range d.r.plugins {
		if p.current != "" {
			if desc, ok := p.versions[p.current].Processes[t]; ok {
				return desc, true
			}
		}
	}
	return contract.ProcessDescriptor{}, false
}

func capHash(c contract.Capability) string {
	b, _ := json.Marshal(struct {
		In, Out json.RawMessage
		SE      contract.SideEffect
		By      []contract.Caller
		EP      string
	}{c.InputSchema, c.OutputSchema, c.SideEffect, c.CallableBy, c.Endpoint})
	return contract.Hash(b)
}

func lastVersion(p *plugin) string {
	last := ""
	for v := range p.versions {
		if last == "" || semverLess(last, v) {
			last = v
		}
	}
	return last
}

func semverLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3; i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x < y
		}
	}
	return false
}

func containsStr(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
