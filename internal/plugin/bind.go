package plugin

import (
	"fmt"
	"slices"
	"strings"

	"github.com/alex2025-sh/ai-workbench/internal/task"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
)

// Bound 是一个求好的绑定参数。
type Bound struct {
	Name, Label, Value string
	Editable           bool
}

// bind 在服务端求节点上配置的绑定值：取任务原始字段，不经过脱敏，也不接受前端传来的值。
func bind(a Action, np tasktype.NodePlugin, t *task.Task, user string) []Bound {
	vals := tasktype.DecodeValues(t.Fields)
	raw := func(name string) (string, bool) {
		if name == tasktype.KeyPlaceholder {
			return t.BizKey, true
		}
		if v, ok := vals[name]; ok && v != nil {
			return fmt.Sprint(v), true
		}
		return "", false
	}
	var out []Bound
	for _, p := range a.Params {
		b, ok := np.Bind[p.Name]
		if !ok {
			continue
		}
		v := ""
		switch b.From {
		case tasktype.BindField:
			v, _ = raw(b.Value)
		case tasktype.BindConst:
			v = b.Value
		case tasktype.BindUser:
			v = user
		case tasktype.BindTemplate:
			v = tasktype.Render(b.Value, raw)
		}
		if v == "" {
			continue // 任务里没有值：交给用户填写
		}
		out = append(out, Bound{Name: p.Name, Label: p.Label, Value: v, Editable: b.Editable})
	}
	return out
}

// merge 把只读的绑定值盖在用户输入上，返回完整表单与只读参数名。
func merge(input Form, bound []Bound) (Form, []string) {
	out := Form{}
	for k, v := range input {
		out[k] = v
	}
	var locked []string
	for _, b := range bound {
		if !b.Editable {
			out[b.Name] = b.Value
			locked = append(locked, b.Name)
		} else if _, ok := out[b.Name]; !ok {
			out[b.Name] = b.Value
		}
	}
	return out, locked
}

// Issues 校验任务类型里引用的插件：插件、动作、参数与结果是否存在，必填参数是否绑定。发布前执行。
func (s *Service) Issues(t *tasktype.TaskType) []tasktype.Issue {
	var out []tasktype.Issue
	for i, n := range t.Nodes {
		for j, np := range n.Plugins {
			out = append(out, s.pluginIssues(np, fmt.Sprintf("nodes.%d.plugins.%d", i, j))...)
		}
	}
	out = append(out, s.flowIssues(t)...)
	out = append(out, s.inlineIssues(t)...)
	out = append(out, s.levelIssues(t)...)
	slices.SortStableFunc(out, func(a, b tasktype.Issue) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// flowIssues 校验插件的审批流程任务类型：审批任务只是单据某一步的视图，随单据通过、驳回或撤回而完结，
// 所以节点上不能配置「已处理」「无需处理」，否则任务关了、单据还停在待审批。
func (s *Service) flowIssues(t *tasktype.TaskType) []tasktype.Issue {
	var out []tasktype.Issue
	for _, k := range s.keys {
		m := s.plugins[k].m
		if m.Object == nil || m.Object.Flow.TaskType != t.Key {
			continue
		}
		for i, n := range t.Nodes {
			for _, a := range []string{tasktype.ActionClose, tasktype.ActionNoResponse} {
				if n.Has(a) {
					out = append(out, tasktype.Issue{Path: fmt.Sprintf("nodes.%d.actions", i),
						Message: fmt.Sprintf("这是「%s」的审批流程，任务随单据结束，节点不能启用 %s", m.Object.Name, a)})
				}
			}
		}
	}
	return out
}

// pluginIssues 用当前清单校验节点上的一个插件配置。只依赖清单，所以发布时和运行时都能用：
// 插件升级后，已发布、甚至正在进行中的旧版本任务类型也会在用到时被检查出来。
func (s *Service) pluginIssues(np tasktype.NodePlugin, p string) []tasktype.Issue {
	var out []tasktype.Issue
	add := func(path, format string, args ...any) {
		out = append(out, tasktype.Issue{Path: p + path, Message: fmt.Sprintf(format, args...)})
	}
	m := s.Manifest(np.Plugin)
	if m == nil {
		add(".plugin", "插件 %s 不存在", np.Plugin)
		return out
	}
	params, outcomes := map[string]bool{}, map[string]bool{}
	for k, key := range np.Actions {
		a, ok := m.Action(key)
		if !ok {
			add(fmt.Sprintf(".actions.%d", k), "插件「%s」没有动作 %s", m.Name, key)
			continue
		}
		if a.Outcome != "" {
			outcomes[a.Outcome] = true
		}
		if a.Handler == HandlerSubmit { // 发起申请的节点还能按单据的最终结果推动任务
			for _, o := range PhaseOutcomes() {
				outcomes[o] = true
			}
		}
		for _, pr := range a.Params {
			params[pr.Name] = true
			if _, bound := np.Bind[pr.Name]; pr.Required && !bound {
				add(".bind."+pr.Name, "「%s」需要绑定参数「%s」", a.Label, pr.Label)
			}
		}
	}
	for name := range np.Bind {
		if !params[name] {
			add(".bind."+name, "启用的动作没有参数 %s", name)
		}
	}
	for o := range np.On {
		if !outcomes[o] {
			add(".on."+o, "启用的动作不会产生结果 %s", o)
		}
	}
	return out
}

// usable 报告节点上的这个插件配置在当前清单下是否还完整。不完整的整个停用：按钮不显示、调用被拒绝，
// 只影响这一个节点上的这一个插件，任务本身和其他插件照常工作。
func (s *Service) usable(np tasktype.NodePlugin) bool { return len(s.pluginIssues(np, "")) == 0 }

// enabled 返回节点上启用了某动作、且配置完整的插件配置。
func (s *Service) enabled(n tasktype.Node, key string) (tasktype.NodePlugin, error) {
	np, ok := n.PluginAction(key)
	if !ok {
		return np, fmt.Errorf("%w: %s is not enabled on this node", task.ErrState, key)
	}
	if !s.usable(np) {
		return np, fmt.Errorf("%w: %w", task.ErrState, ErrMisconfigured)
	}
	return np, nil
}

// reviewedAgain 报告节点上「通过」之后，任务是否还会走到另一个启用了「通过」的节点，并返回那个节点。
// 申请单只有一级审批：第一次通过就去业务方执行，后面的审批节点不会起作用。
func (s *Service) reviewedAgain(t *tasktype.TaskType, n tasktype.Node, key string) (tasktype.Node, bool) {
	np, _ := pluginOn(n, key)
	a, ok := s.plugins[key].m.byHandler(HandlerApprove)
	if !ok || np.On[a.Outcome] != tasktype.MoveNext {
		return tasktype.Node{}, false
	}
	for next, ok := t.Next(n.ID); ok; next, ok = t.Next(next.ID) {
		if s.handles(next, key, HandlerApprove) {
			return next, true
		}
	}
	return tasktype.Node{}, false
}

// levelIssues 拒绝把审批配成多级：看起来有两级，实际第一级通过就已经执行。
func (s *Service) levelIssues(t *tasktype.TaskType) []tasktype.Issue {
	var out []tasktype.Issue
	for i, n := range t.Nodes {
		for j, np := range n.Plugins {
			if !s.handles(n, np.Plugin, HandlerApprove) {
				continue
			}
			if next, ok := s.reviewedAgain(t, n, np.Plugin); ok {
				m := s.plugins[np.Plugin].m
				out = append(out, tasktype.Issue{Path: fmt.Sprintf("nodes.%d.plugins.%d.on", i, j),
					Message: fmt.Sprintf("「%s」目前只支持一级审批：在「%s」通过后会立即执行，不会等「%s」审批", m.Object.Name, n.Name, next.Name)})
			}
		}
	}
	return out
}

// inlineIssues 校验「同一任务里审批」的配置：发起节点提交后进入下一个节点、且那个节点负责通过时，
// 驳回必须退回发起节点（rejected: back），否则任务随驳回完结，申请人就没有地方修改重提了。
func (s *Service) inlineIssues(t *tasktype.TaskType) []tasktype.Issue {
	var out []tasktype.Issue
	for i, n := range t.Nodes {
		next, ok := t.Next(n.ID)
		if !ok {
			continue
		}
		for _, np := range n.Plugins {
			e := s.plugins[np.Plugin]
			if e == nil || e.m.Object == nil || !s.handles(n, np.Plugin, HandlerSubmit) || !s.handles(next, np.Plugin, HandlerApprove) {
				continue
			}
			submit, _ := e.m.byHandler(HandlerSubmit)
			if np.On[submit.Outcome] != tasktype.MoveNext {
				continue
			}
			review, _ := pluginOn(next, np.Plugin)
			reject, ok := e.m.byHandler(HandlerReject)
			if ok && slices.Contains(review.Actions, reject.Key) && review.On[reject.Outcome] != tasktype.MoveBack {
				out = append(out, tasktype.Issue{Path: fmt.Sprintf("nodes.%d.plugins", i+1),
					Message: fmt.Sprintf("「%s」在本任务里审批：「%s」后必须退回「%s」，申请人才能修改重提", e.m.Object.Name, reject.Label, n.Name)})
			}
		}
	}
	return out
}
