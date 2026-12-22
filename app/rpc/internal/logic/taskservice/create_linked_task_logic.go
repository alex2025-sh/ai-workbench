package taskservicelogic

import (
	"context"

	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/rpcx"
	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/svc"
	"github.com/alex2025-sh/ai-workbench/app/rpc/pb"
	"github.com/alex2025-sh/ai-workbench/internal/assign"
	"github.com/alex2025-sh/ai-workbench/internal/task"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"

	"github.com/zeromicro/go-zero/core/logx"
)

type CreateLinkedTaskLogic struct {
	ctx    context.Context
	svcCtx *svc.ServiceContext
	logx.Logger
}

func NewCreateLinkedTaskLogic(ctx context.Context, svcCtx *svc.ServiceContext) *CreateLinkedTaskLogic {
	return &CreateLinkedTaskLogic{
		ctx:    ctx,
		svcCtx: svcCtx,
		Logger: logx.WithContext(ctx),
	}
}

// 从任务发起一个关联的审批流任务（节点启用了 create_task）。处理人发起时直接提交到审批节点；
func (l *CreateLinkedTaskLogic) CreateLinkedTask(in *pb.CreateLinkedTaskReq) (*pb.TaskSummary, error) {
	c, err := rpcx.RequireCaller(l.ctx, l.svcCtx)
	if err != nil {
		return nil, err
	}
	origin, err := l.svcCtx.Tasks.Get(l.ctx, in.Id)
	if err != nil {
		return nil, rpcx.Err(err)
	}
	def, err := l.svcCtx.Registry.Load(l.ctx, origin.TaskType, origin.TypeVersion)
	if err != nil {
		return nil, rpcx.Err(err)
	}
	if origin.AssigneeID != c.User {
		return nil, rpcx.Err(task.ErrForbidden)
	}
	node, _, _ := def.Node(origin.NodeID)
	if node.Create == nil {
		return nil, rpcx.Err(task.ErrState)
	}
	target, version, err := l.svcCtx.Registry.Latest(l.ctx, node.Create.TaskType)
	if err != nil {
		return nil, rpcx.Err(err)
	}
	prefill := node.Create.Prefill(origin.BizKey, tasktype.DecodeValues(origin.Fields))
	vals, fields, err := rpcx.FormFields(target, prefill, in.FieldsJson, !in.ByAi)
	if err != nil {
		return nil, err
	}
	expect := in.ExpectNode
	if expect == "" {
		expect = origin.NodeID
	}
	cmd := task.CreateCmd{TaskType: target.Key, Version: version, Fields: fields, Actor: c.User,
		Target: assign.Target{Assignee: c.User, By: "creator"}, Ext: task.Ext{ByAI: in.ByAi}}
	var submit *task.Event
	if !in.ByAi {
		submit = &task.Event{Kind: task.EvAct, Action: tasktype.ActionSubmit, Actor: c.User, Fields: fields}
		if submit.Target, err = rpcx.ResolveNext(l.ctx, l.svcCtx, target.Nodes[1], vals, origin.BizKey, []string{c.User}); err != nil {
			return nil, rpcx.Err(err)
		}
	}
	t, err := l.svcCtx.Tasks.CreateLinked(l.ctx, origin.ID, task.Event{Kind: task.EvAct, Action: tasktype.ActionCreateTask, Actor: c.User, ExpectNode: expect}, cmd, submit)
	if err != nil {
		return nil, rpcx.Err(err)
	}
	s, err := rpcx.Summary(l.ctx, l.svcCtx, t, c)
	return s, rpcx.Err(err)
}
