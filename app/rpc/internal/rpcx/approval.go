package rpcx

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/svc"
	"github.com/alex2025-sh/ai-workbench/app/rpc/pb"
	"github.com/alex2025-sh/ai-workbench/internal/assign"
	"github.com/alex2025-sh/ai-workbench/internal/task"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
)

// FormFields 把提交的内容合并到 cur 上并校验，返回合并后的值与要写入的 JSON。不合法时返回 InvalidArgument，原因可以直接展示。
func FormFields(def *tasktype.TaskType, cur tasktype.Values, raw []byte, requireAll bool) (tasktype.Values, json.RawMessage, error) {
	vals, err := def.Merge(cur, raw)
	if err == nil {
		err = def.CheckValues(vals, requireAll)
	}
	if err != nil {
		return nil, nil, Invalid("%s", err)
	}
	out, err := json.Marshal(vals)
	return vals, out, err
}

// ResolveNext 求下一个节点的处理人；下一个节点是审批节点时，提交过的人不在候选范围内。
func ResolveNext(ctx context.Context, s *svc.ServiceContext, next tasktype.Node, vals tasktype.Values, key string, submitters []string) (assign.Target, error) {
	if next.Has(tasktype.ActionApprove) {
		if next = assign.Without(next, submitters); next.Assignee.Kind == tasktype.AssigneePool && len(next.Assignee.Users) == 0 {
			return assign.Target{}, fmt.Errorf("%w: 「%s」没有其他人可以审批", task.ErrState, next.Name)
		}
	}
	return s.Assign.Resolve(ctx, next, assign.WithKey(vals, key))
}

// Form 组装前端插件的表单：节点启用了 create_task 时是新任务的字段与默认值，否则是当前任务的内容。
func Form(ctx context.Context, s *svc.ServiceContext, t *task.Task, c Caller) (*pb.TaskForm, error) {
	def, err := s.Registry.Load(ctx, t.TaskType, t.TypeVersion)
	if err != nil {
		return nil, err
	}
	p, err := PermsOf(ctx, s, def, t, c)
	if err != nil {
		return nil, err
	}
	if !p.View {
		return nil, status.Error(codes.PermissionDenied, "you are not involved in this task")
	}
	node, _, _ := def.Node(t.NodeID)
	if !def.Approval() && node.Create == nil {
		return nil, fmt.Errorf("%w: this node has no form", task.ErrState)
	}
	out := &pb.TaskForm{TaskId: t.ID, NodeId: t.NodeID, Version: t.Version}
	if p.Act {
		for _, a := range tasktype.PluginActions {
			if node.Has(a) {
				out.Actions = append(out.Actions, a)
			}
		}
	}
	form, vals := def, tasktype.DecodeValues(t.Fields)
	next, hasNext := def.Next(t.NodeID)
	if node.Create != nil {
		if form, _, err = s.Registry.Latest(ctx, node.Create.TaskType); err != nil {
			return nil, err
		}
		vals = node.Create.Prefill(t.BizKey, vals)
		next, hasNext = form.Nodes[1], true
	} else if out.Note, err = rejectNote(ctx, s, t.ID); err != nil {
		return nil, err
	}
	if hasNext {
		out.NextAssignee = next.Name
	}
	out.Title = form.Name
	for _, f := range form.Fields {
		ff := &pb.FormField{Name: f.Name, Label: f.Label, Type: f.Type, Required: f.Required}
		if ff.Label == "" {
			ff.Label = f.Name
		}
		if ff.Type == "" {
			ff.Type = tasktype.FieldText
		}
		for _, o := range f.Options {
			ff.Options = append(ff.Options, &pb.KV{Label: o.Label, Value: o.Value})
		}
		if v := vals[f.Name]; v != nil {
			ff.Value = fmt.Sprint(v)
		}
		out.Fields = append(out.Fields, ff)
	}
	return out, nil
}

// rejectNote 返回还没有重新提交的驳回原因。
func rejectNote(ctx context.Context, s *svc.ServiceContext, id int64) (string, error) {
	hist, err := s.Tasks.History(ctx, id)
	if err != nil {
		return "", err
	}
	for _, h := range slices.Backward(hist) {
		switch h.Kind {
		case tasktype.ActionSubmit:
			return "", nil
		case tasktype.ActionReject:
			var d struct {
				Note string `json:"note"`
			}
			err := json.Unmarshal(h.Detail, &d)
			return d.Note, err
		}
	}
	return "", nil
}

// pluginOption 是打开前端插件的按钮。节点上在插件里完成的动作（提交、审批、发起关联任务）合成这一个按钮。
func pluginOption(ctx context.Context, s *svc.ServiceContext, t *task.Task, node tasktype.Node, vals tasktype.Values) (*pb.ActionOption, error) {
	launch, err := json.Marshal(node.Plugin.Launch.Render(t.BizKey, vals))
	if err != nil {
		return nil, err
	}
	o := &pb.ActionOption{Key: "plugin", Label: node.Plugin.Label, LaunchJson: launch}
	if node.Create != nil && len(t.Ext.Links) > 0 {
		open, err := s.Tasks.OpenLinked(ctx, t, node.Create.TaskType)
		if err != nil {
			return nil, err
		}
		if open != nil {
			o.DisabledReason = "已有进行中的申请，处理完才能再次发起"
		}
	}
	return o, nil
}

// linkedPB 组装关联任务。标题按目标任务类型渲染并脱敏；没有权限打开的只有标题与状态。
func linkedPB(ctx context.Context, s *svc.ServiceContext, t *task.Task, c Caller) ([]*pb.LinkedTask, error) {
	list, err := s.Tasks.Linked(ctx, t)
	if err != nil {
		return nil, err
	}
	var out []*pb.LinkedTask
	for i := range list {
		l := &list[i]
		def, err := s.Registry.Load(ctx, l.TaskType, l.TypeVersion)
		if err != nil {
			return nil, err
		}
		can, err := s.Tasks.CanView(ctx, l, c.User, c.Admin)
		if err != nil {
			return nil, err
		}
		card := def.RenderCard(l.NodeID, l.BizKey, tasktype.DecodeValues(l.Fields), "")
		out = append(out, &pb.LinkedTask{Id: l.ID, Rel: t.Ext.Links[i].Rel, TaskTypeName: def.Name, Title: card.Title,
			Status: pb.TaskStatus(task.StatusToProto(l.Status)), Resolution: string(l.Resolution), NodeName: card.NodeName, AssigneeId: l.AssigneeID, CanOpen: can})
	}
	return out, nil
}

// calloutPB 组装审批通过后外部调用的结果。
func calloutPB(s *svc.ServiceContext, t *task.Task, c Caller) *pb.CalloutResult {
	r := t.Ext.Callout
	if r == nil {
		return nil
	}
	return &pb.CalloutResult{Label: s.Callouts.Label(r.Name), Status: r.Status, ExternalId: r.ExternalID, Error: r.Error, Uncertain: r.Uncertain,
		CanRetry: r.Status == task.CalloutFailed && (c.Admin || c.User == t.AssigneeID)}
}
