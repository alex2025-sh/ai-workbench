package pluginservicelogic

import (
	"context"

	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/rpcx"
	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/svc"
	"github.com/alex2025-sh/ai-workbench/app/rpc/pb"

	"github.com/zeromicro/go-zero/core/logx"
)

type ListPluginsLogic struct {
	ctx    context.Context
	svcCtx *svc.ServiceContext
	logx.Logger
}

func NewListPluginsLogic(ctx context.Context, svcCtx *svc.ServiceContext) *ListPluginsLogic {
	return &ListPluginsLogic{
		ctx:    ctx,
		svcCtx: svcCtx,
		Logger: logx.WithContext(ctx),
	}
}

// 插件清单：动作、单据状态、可绑定的参数（Admin 配置页与扩展区共用）
func (l *ListPluginsLogic) ListPlugins(in *pb.Empty) (*pb.ListPluginsResp, error) {
	if _, err := rpcx.RequireCaller(l.ctx, l.svcCtx); err != nil {
		return nil, err
	}
	return &pb.ListPluginsResp{ManifestJson: l.svcCtx.Plugins.Manifests()}, nil
}
