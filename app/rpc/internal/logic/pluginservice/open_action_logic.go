package pluginservicelogic

import (
	"context"

	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/rpcx"
	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/svc"
	"github.com/alex2025-sh/ai-workbench/app/rpc/pb"
	"github.com/alex2025-sh/ai-workbench/internal/plugin"

	"github.com/zeromicro/go-zero/core/logx"
)

type OpenActionLogic struct {
	ctx    context.Context
	svcCtx *svc.ServiceContext
	logx.Logger
}

func NewOpenActionLogic(ctx context.Context, svcCtx *svc.ServiceContext) *OpenActionLogic {
	return &OpenActionLogic{
		ctx:    ctx,
		svcCtx: svcCtx,
		Logger: logx.WithContext(ctx),
	}
}

// 打开动作的界面：返回服务端求好的绑定值；任务已有单据时一并返回
func (l *OpenActionLogic) OpenAction(in *pb.OpenActionReq) (*pb.OpenActionResp, error) {
	c, err := rpcx.RequireCaller(l.ctx, l.svcCtx)
	if err != nil {
		return nil, err
	}
	o, err := l.svcCtx.Plugins.Open(l.ctx, rpcx.PluginCaller(c), plugin.Origin{TaskID: in.GetOrigin().GetTaskId(), NodeID: in.GetOrigin().GetNodeId()}, in.Action)
	if err != nil {
		return nil, rpcx.Err(err)
	}
	out := &pb.OpenActionResp{Object: rpcx.Object(o.Object)}
	for _, b := range o.Bound {
		out.Bound = append(out.Bound, &pb.BoundField{Name: b.Name, Label: b.Label, Display: b.Value, Editable: b.Editable})
	}
	return out, nil
}
