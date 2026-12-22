package taskservicelogic

import (
	"context"

	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/rpcx"
	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/svc"
	"github.com/alex2025-sh/ai-workbench/app/rpc/pb"

	"github.com/zeromicro/go-zero/core/logx"
)

type GetTaskFormLogic struct {
	ctx    context.Context
	svcCtx *svc.ServiceContext
	logx.Logger
}

func NewGetTaskFormLogic(ctx context.Context, svcCtx *svc.ServiceContext) *GetTaskFormLogic {
	return &GetTaskFormLogic{
		ctx:    ctx,
		svcCtx: svcCtx,
		Logger: logx.WithContext(ctx),
	}
}

// 前端插件的表单内容：发起时是新任务的字段与默认值，提交、审批时是当前任务的内容
func (l *GetTaskFormLogic) GetTaskForm(in *pb.TaskIdReq) (*pb.TaskForm, error) {
	c, err := rpcx.RequireCaller(l.ctx, l.svcCtx)
	if err != nil {
		return nil, err
	}
	t, err := l.svcCtx.Tasks.Get(l.ctx, in.Id)
	if err != nil {
		return nil, rpcx.Err(err)
	}
	f, err := rpcx.Form(l.ctx, l.svcCtx, t, c)
	return f, rpcx.Err(err)
}
