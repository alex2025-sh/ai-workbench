package pluginservicelogic

import (
	"context"

	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/rpcx"
	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/svc"
	"github.com/alex2025-sh/ai-workbench/app/rpc/pb"
	"github.com/alex2025-sh/ai-workbench/internal/plugin"

	"github.com/zeromicro/go-zero/core/logx"
)

type GetObjectLogic struct {
	ctx    context.Context
	svcCtx *svc.ServiceContext
	logx.Logger
}

func NewGetObjectLogic(ctx context.Context, svcCtx *svc.ServiceContext) *GetObjectLogic {
	return &GetObjectLogic{
		ctx:    ctx,
		svcCtx: svcCtx,
		Logger: logx.WithContext(ctx),
	}
}

// 查询单据
func (l *GetObjectLogic) GetObject(in *pb.GetObjectReq) (*pb.ObjectView, error) {
	c, err := rpcx.RequireCaller(l.ctx, l.svcCtx)
	if err != nil {
		return nil, err
	}
	v, err := l.svcCtx.Plugins.Get(l.ctx, rpcx.PluginCaller(c), plugin.Ref{Type: in.GetRef().GetType(), ID: in.GetRef().GetId()})
	if err != nil {
		return nil, rpcx.Err(err)
	}
	return rpcx.Object(v), nil
}
