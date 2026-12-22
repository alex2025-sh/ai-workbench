package catalogservicelogic

import (
	"context"

	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/identity"
	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/svc"
	"github.com/alex2025-sh/ai-workbench/app/rpc/pb"

	"github.com/zeromicro/go-zero/core/logx"
)

type ListCalloutsLogic struct {
	ctx    context.Context
	svcCtx *svc.ServiceContext
	logx.Logger
}

func NewListCalloutsLogic(ctx context.Context, svcCtx *svc.ServiceContext) *ListCalloutsLogic {
	return &ListCalloutsLogic{
		ctx:    ctx,
		svcCtx: svcCtx,
		Logger: logx.WithContext(ctx),
	}
}

// 审批通过后可以调用的外部接口（任务类型的 on_approved）
func (l *ListCalloutsLogic) ListCallouts(in *pb.Empty) (*pb.NameList, error) {
	if _, err := identity.Require(l.ctx); err != nil {
		return nil, err
	}
	return &pb.NameList{Names: l.svcCtx.Callouts.Names()}, nil
}
