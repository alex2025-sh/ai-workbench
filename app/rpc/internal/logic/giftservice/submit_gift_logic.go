package giftservicelogic

import (
	"context"

	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/rpcx"
	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/svc"
	"github.com/alex2025-sh/ai-workbench/app/rpc/pb"

	"github.com/zeromicro/go-zero/core/logx"
)

type SubmitGiftLogic struct {
	ctx    context.Context
	svcCtx *svc.ServiceContext
	logx.Logger
}

func NewSubmitGiftLogic(ctx context.Context, svcCtx *svc.ServiceContext) *SubmitGiftLogic {
	return &SubmitGiftLogic{
		ctx:    ctx,
		svcCtx: svcCtx,
		Logger: logx.WithContext(ctx),
	}
}

// 提交申请。在信号任务上：创建礼物任务并直接交给 COE；在礼物任务上：RM 修改后（重新）提交
func (l *SubmitGiftLogic) SubmitGift(in *pb.SubmitGiftReq) (*pb.TaskSummary, error) {
	c, err := rpcx.RequireCaller(l.ctx, l.svcCtx)
	if err != nil {
		return nil, err
	}
	t, err := l.svcCtx.Gift.Submit(l.ctx, c.User, in.TaskId, in.FieldsJson, in.ByAi, in.ExpectVersion)
	if err != nil {
		return nil, rpcx.Err(err)
	}
	s, err := rpcx.Summary(l.ctx, l.svcCtx, t, c)
	return s, rpcx.Err(err)
}
