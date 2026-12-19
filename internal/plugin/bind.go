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
			p := fmt.Sprintf("nodes.%d.plugins.%d", i, j)
			add := func(path, format string, args ...any) {
				out = append(out, tasktype.Issue{Path: p + path, Message: fmt.Sprintf(format, args...)})
			}
			m := s.Manifest(np.Plugin)
			if m == nil {
				add(".plugin", "插件 %s 不存在", np.Plugin)
				continue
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
		}
	}
	slices.SortStableFunc(out, func(a, b tasktype.Issue) int { return strings.Compare(a.Path, b.Path) })
	return out
}
