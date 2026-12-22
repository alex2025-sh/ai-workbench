package taskservicelogic

import (
	"context"

	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/rpcx"
	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/svc"
	"github.com/alex2025-sh/ai-workbench/app/rpc/pb"
	"github.com/alex2025-sh/ai-workbench/internal/task"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
	"strings"
	"time"

	"github.com/zeromicro/go-zero/core/logx"
)

type ActTaskLogic struct {
	ctx    context.Context
	svcCtx *svc.ServiceContext
	logx.Logger
}

func NewActTaskLogic(ctx context.Context, svcCtx *svc.ServiceContext) *ActTaskLogic {
	return &ActTaskLogic{
		ctx:    ctx,
		svcCtx: svcCtx,
		Logger: logx.WithContext(ctx),
	}
}

// 节点动作：close、no_response、snooze、escalate，以及审批流的 submit、withdraw、approve、reject（link 在前端打开，不经过后端）
func (l *ActTaskLogic) ActTask(in *pb.ActTaskReq) (*pb.TaskSummary, error) {
	c, err := rpcx.RequireCaller(l.ctx, l.svcCtx)
	if err != nil {
		return nil, err
	}
	ev := task.Event{Kind: task.EvAct, Actor: c.User, Action: in.Action, Note: strings.TrimSpace(in.Note), ExpectNode: in.ExpectNode,
		Snooze: time.Duration(in.SnoozeMs) * time.Millisecond, ExpectVersion: in.ExpectVersion}
	switch in.Action {
	case tasktype.ActionClose, tasktype.ActionNoResponse, tasktype.ActionSnooze, tasktype.ActionWithdraw:
	case tasktype.ActionReject:
		if ev.Note == "" {
			return nil, rpcx.Invalid("请填写驳回原因")
		}
		if ev.ExpectVersion == 0 {
			return nil, rpcx.Invalid("expect_version is required")
		}
	case tasktype.ActionEscalate, tasktype.ActionSubmit, tasktype.ActionApprove:
		if in.Action == tasktype.ActionApprove && ev.ExpectVersion == 0 {
			return nil, rpcx.Invalid("expect_version is required") // 驳回后可能已经改过内容，必须确认批的是看到的那一版
		}
		if err := l.advance(in, &ev); err != nil {
			return nil, rpcx.Err(err)
		}
	default:
		return nil, rpcx.Invalid("unknown action %q", in.Action)
	}
	t, err := l.svcCtx.Tasks.Do(l.ctx, in.Id, ev)
	if err != nil {
		return nil, rpcx.Err(err)
	}
	s, err := rpcx.Summary(l.ctx, l.svcCtx, t, c)
	return s, rpcx.Err(err)
}

// advance 为会进入下一个节点的动作准备事件：提交的内容，以及在事务外求好的下一个处理人。
// 准备期间任务有变化时由 Apply 拒绝（ErrStale）。
func (l *ActTaskLogic) advance(in *pb.ActTaskReq, ev *task.Event) error {
	t, err := l.svcCtx.Tasks.Get(l.ctx, in.Id)
	if err != nil {
		return err
	}
	def, err := l.svcCtx.Registry.Load(l.ctx, t.TaskType, t.TypeVersion)
	if err != nil {
		return err
	}
	if ev.ExpectNode == "" {
		ev.ExpectNode = t.NodeID
	}
	vals := tasktype.DecodeValues(t.Fields)
	submitters := t.Ext.Submitters
	if in.Action == tasktype.ActionSubmit {
		if vals, ev.Fields, err = rpcx.FormFields(def, vals, in.FieldsJson, true); err != nil {
			return err
		}
		if ev.ExpectVersion == 0 {
			ev.ExpectVersion = t.Version
		}
		submitters = append([]string{ev.Actor}, submitters...)
	}
	next, ok := def.Next(t.NodeID)
	if !ok {
		if in.Action == tasktype.ActionApprove {
			return nil // 最后一级：通过后任务完结
		}
		return task.ErrState
	}
	ev.Target, err = rpcx.ResolveNext(l.ctx, l.svcCtx, next, vals, t.BizKey, submitters)
	return err
}
