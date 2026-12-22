// Package rpcx 是各 logic 共用的转换：领域错误 → gRPC 状态码、任务 → TaskSummary / TaskDetail。
package rpcx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/identity"
	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/svc"
	"github.com/alex2025-sh/ai-workbench/app/rpc/pb"
	"github.com/alex2025-sh/ai-workbench/internal/gift"
	"github.com/alex2025-sh/ai-workbench/internal/registry"
	"github.com/alex2025-sh/ai-workbench/internal/source"
	"github.com/alex2025-sh/ai-workbench/internal/task"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
)

// Err 把领域错误映射为 gRPC 状态码；已经是 status 的错误原样返回。
func Err(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	code := codes.Internal
	switch {
	case errors.Is(err, task.ErrNotFound), errors.Is(err, registry.ErrNotFound), errors.Is(err, registry.ErrUnpublished):
		code = codes.NotFound
	case errors.Is(err, task.ErrForbidden):
		code = codes.PermissionDenied
	case errors.Is(err, task.ErrState), errors.Is(err, registry.ErrInvalidDraft):
		code = codes.FailedPrecondition
	case errors.Is(err, task.ErrStale), errors.Is(err, registry.ErrConflict):
		code = codes.Aborted
	case errors.Is(err, registry.ErrExists):
		code = codes.AlreadyExists
	case errors.Is(err, source.ErrBadEnvelope), errors.Is(err, gift.ErrInvalid):
		code = codes.InvalidArgument
	}
	return status.Error(code, err.Error())
}

// Invalid 返回 InvalidArgument。
func Invalid(format string, args ...any) error {
	return status.Errorf(codes.InvalidArgument, format, args...)
}

// Caller 是调用人：身份与是否有 task.admin。
type Caller struct {
	User  string
	Admin bool
}

// RequireCaller 读取调用人。
func RequireCaller(ctx context.Context, s *svc.ServiceContext) (Caller, error) {
	u, err := identity.Require(ctx)
	if err != nil {
		return Caller{}, err
	}
	admin, err := identity.Allowed(ctx, s.Authz, u, identity.PermTaskAdmin)
	return Caller{User: u, Admin: admin}, err
}

// Millis 把可空时间转为 Unix 毫秒，空为 0。
func Millis(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.UnixMilli()
}

// Issues 转换校验问题。
func Issues(in []tasktype.Issue) []*pb.Issue {
	out := make([]*pb.Issue, 0, len(in))
	for _, i := range in {
		out = append(out, &pb.Issue{Path: i.Path, Message: i.Message})
	}
	return out
}

// CardPB 转换卡片。
func CardPB(c tasktype.RenderedCard) *pb.Card {
	out := &pb.Card{Title: c.Title, NodeName: c.NodeName}
	for _, f := range c.Fields {
		out.Fields = append(out.Fields, &pb.KV{Label: f.Label, Value: f.Value})
	}
	if c.Link != nil {
		out.Link = &pb.KV{Label: c.Link.Label, Value: c.Link.Value}
	}
	return out
}

// ActionLabels 是动作的按钮文字（link 用节点配置的文字）。
var ActionLabels = map[string]string{
	tasktype.ActionClose:      "已处理",
	tasktype.ActionNoResponse: "无需处理",
	tasktype.ActionSnooze:     "推迟",
	tasktype.ActionEscalate:   "升级",
}

// Perms 是调用人对任务的操作权限。
type Perms struct {
	View, Act, Start, Claim, Transfer bool
}

// PermsOf 求调用人对任务的操作权限，规则与 task.Apply 一致（Apply 仍会再校验）。
func PermsOf(ctx context.Context, s *svc.ServiceContext, def *tasktype.TaskType, t *task.Task, c Caller) (Perms, error) {
	node, _, _ := def.Node(t.NodeID)
	view, err := s.Tasks.CanView(ctx, t, c.User, c.Admin)
	if err != nil {
		return Perms{}, err
	}
	p := Perms{View: view}
	if t.Status.IsTerminal() {
		return p, nil
	}
	mine := t.AssigneeID != "" && t.AssigneeID == c.User
	p.Act = mine
	p.Start = t.Status == task.TaskStatusPending && mine && !tasktype.IsGift(t.TaskType)
	p.Claim = t.Status == task.TaskStatusUnassigned && node.Claim()
	p.Transfer = c.Admin || (mine && node.Has(tasktype.ActionTransfer))
	return p, nil
}

// Summary 组装 TaskSummary。
func Summary(ctx context.Context, s *svc.ServiceContext, t *task.Task, c Caller) (*pb.TaskSummary, error) {
	def, err := s.Registry.Load(ctx, t.TaskType, t.TypeVersion)
	if err != nil {
		return nil, err
	}
	p, err := PermsOf(ctx, s, def, t, c)
	if err != nil {
		return nil, err
	}
	return summary(ctx, s, def, t, p)
}

func summary(ctx context.Context, s *svc.ServiceContext, def *tasktype.TaskType, t *task.Task, p Perms) (*pb.TaskSummary, error) {
	vals := tasktype.DecodeValues(t.Fields)
	out := &pb.TaskSummary{
		Id: t.ID, TaskTypeKey: t.TaskType, TaskTypeName: def.Name, TaskTypeVersion: int32(t.TypeVersion), BizKey: t.BizKey,
		Status: pb.TaskStatus(task.StatusToProto(t.Status)), Priority: pb.TaskPriority(task.PriorityToProto(t.Priority)),
		AssigneeId: t.AssigneeID, NodeId: t.NodeID, Resolution: string(t.Resolution),
		SnoozeUntil: Millis(t.SnoozeUntil), CreatedAt: t.CreatedAt.UnixMilli(), UpdatedAt: t.UpdatedAt.UnixMilli(),
		Card:     CardPB(def.RenderCard(t.NodeID, t.BizKey, vals, "")),
		CanStart: p.Start, CanClaim: p.Claim, CanTransfer: p.Transfer, Version: t.Version, ByAi: t.Ext.ByAI,
	}
	node, _, ok := def.Node(t.NodeID)
	if !ok {
		return out, nil
	}
	out.ClaimNode = node.Claim()
	if p.Act {
		b, err := s.Gift.Button(ctx, t)
		if err != nil {
			return nil, err
		}
		if b != nil {
			launch, err := json.Marshal(b.Launch)
			if err != nil {
				return nil, err
			}
			out.Actions = append(out.Actions, &pb.ActionOption{Key: "plugin", Label: b.Label, LaunchJson: launch, DisabledReason: b.Disabled})
		}
	}
	for _, a := range tasktype.Actions {
		if !node.Has(a) {
			continue
		}
		switch a {
		case tasktype.ActionLink:
			if node.Link != nil && p.View {
				out.Actions = append(out.Actions, &pb.ActionOption{Key: a, Label: node.Link.Label, Url: out.Card.GetLink().GetValue()})
			}
			continue
		case tasktype.ActionTransfer:
			continue // 见 can_transfer
		}
		if !p.Act {
			continue
		}
		o := &pb.ActionOption{Key: a, Label: ActionLabels[a]}
		if a == tasktype.ActionClose && tasktype.IsGift(t.TaskType) {
			o.Label = "关闭"
		}
		switch a {
		case tasktype.ActionSnooze:
			for _, d := range node.SnoozeOptions() {
				if v, err := tasktype.ParseDuration(d); err == nil {
					o.SnoozeMs = append(o.SnoozeMs, v.Milliseconds())
				}
			}
		case tasktype.ActionEscalate:
			if next, ok := def.Next(node.ID); ok {
				o.NextNodeName = next.Name
			}
		}
		out.Actions = append(out.Actions, o)
	}
	return out, nil
}

// linked 组装关联任务。没有权限打开的只有标题与状态。
func linked(ctx context.Context, s *svc.ServiceContext, t *task.Task, c Caller) ([]*pb.LinkedTask, error) {
	ids := t.Ext.LinkedIDs
	if t.Ext.OriginID != 0 {
		ids = append([]int64{t.Ext.OriginID}, ids...)
	}
	var out []*pb.LinkedTask
	for _, id := range ids {
		l, err := s.Tasks.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		def, err := s.Registry.Load(ctx, l.TaskType, l.TypeVersion)
		if err != nil {
			return nil, err
		}
		can, err := s.Tasks.CanView(ctx, l, c.User, c.Admin)
		if err != nil {
			return nil, err
		}
		card := def.RenderCard(l.NodeID, l.BizKey, tasktype.DecodeValues(l.Fields), "")
		out = append(out, &pb.LinkedTask{Id: l.ID, Origin: id == t.Ext.OriginID, TaskTypeName: def.Name, Title: card.Title,
			Status: pb.TaskStatus(task.StatusToProto(l.Status)), Resolution: string(l.Resolution), NodeName: card.NodeName,
			AssigneeId: l.AssigneeID, CanOpen: can, Job: jobPB(l.Ext.Job)})
	}
	return out, nil
}

func jobPB(j *task.Job) *pb.JobResult {
	if j == nil {
		return nil
	}
	return &pb.JobResult{Status: j.Status, Id: j.ID, Error: j.Error, Uncertain: j.Uncertain}
}

// Detail 组装 TaskDetail。
func Detail(ctx context.Context, s *svc.ServiceContext, t *task.Task, c Caller) (*pb.TaskDetail, error) {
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
	hist, err := s.Tasks.History(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	sum, err := summary(ctx, s, def, t, p)
	if err != nil {
		return nil, err
	}
	out := &pb.TaskDetail{
		Task:              sum,
		Job:               jobPB(t.Ext.Job),
		CanUpdatePriority: !t.Status.IsTerminal() && ((t.AssigneeID != "" && t.AssigneeID == c.User) || c.Admin),
	}
	out.ReadOnly = !p.Act && !p.Claim && !p.Transfer
	for _, kv := range def.Masked(t.BizKey, tasktype.DecodeValues(t.Fields)) {
		out.Fields = append(out.Fields, &pb.KV{Label: kv.Label, Value: kv.Value})
	}
	if out.Linked, err = linked(ctx, s, t, c); err != nil {
		return nil, err
	}
	visited := map[string]bool{t.NodeID: true}
	for _, h := range hist {
		if h.Kind == string(task.EvTransfer) {
			out.TransferCount++
		}
		visited[h.NodeID] = true
		name := h.NodeID
		if n, _, ok := def.Node(h.NodeID); ok {
			name = n.Name
		}
		out.History = append(out.History, &pb.HistoryItem{Kind: h.Kind, Actor: h.Actor, NodeId: h.NodeID, NodeName: name,
			FromStatus: pb.TaskStatus(task.StatusToProto(h.FromStatus)), ToStatus: pb.TaskStatus(task.StatusToProto(h.ToStatus)),
			DetailJson: h.Detail, At: h.At.UnixMilli()})
	}
	for _, n := range def.Nodes {
		actions := n.Actions
		if tasktype.IsGift(def.Key) {
			actions = gift.NodeActions(n)
		}
		out.Nodes = append(out.Nodes, &pb.NodeView{Id: n.ID, Name: n.Name, Assignee: AssigneeText(def, n.Assignee),
			Current: n.ID == t.NodeID && !t.Status.IsTerminal(), Visited: visited[n.ID], Actions: actions})
	}
	return out, nil
}

// AssigneeText 是分配器的文字说明。
func AssigneeText(def *tasktype.TaskType, a tasktype.Assignee) string {
	switch a.Kind {
	case tasktype.AssigneeRelation:
		field := a.Field
		if f, ok := def.Field(a.Field); ok && f.Label != "" {
			field = f.Label
		}
		return fmt.Sprintf("业务关系 %s（%s），查不到时交给 %s", a.Relation, field, a.Fallback)
	case tasktype.AssigneePool:
		return fmt.Sprintf("从 %s 中随机分配", strings.Join(a.Users, "、"))
	case tasktype.AssigneeClaim:
		if a.RemindAfter != "" {
			return fmt.Sprintf("通知到群 %s 认领，%s 无人认领再提醒一次", a.Chat, a.RemindAfter)
		}
		return fmt.Sprintf("通知到群 %s 认领", a.Chat)
	}
	return ""
}
