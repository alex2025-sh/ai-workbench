package pluginservicelogic

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/rpcx"
	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/svc"
	"github.com/alex2025-sh/ai-workbench/app/rpc/pb"
	"github.com/alex2025-sh/ai-workbench/internal/plugin"

	"github.com/zeromicro/go-zero/core/logx"
)

type InvokeActionLogic struct {
	ctx    context.Context
	svcCtx *svc.ServiceContext
	logx.Logger
}

func NewInvokeActionLogic(ctx context.Context, svcCtx *svc.ServiceContext) *InvokeActionLogic {
	return &InvokeActionLogic{
		ctx:    ctx,
		svcCtx: svcCtx,
		Logger: logx.WithContext(ctx),
	}
}

// 执行动作。写操作必须带 idem_key，重复提交返回同一张单据
func (l *InvokeActionLogic) InvokeAction(in *pb.InvokeActionReq) (*pb.InvokeActionResp, error) {
	c, err := rpcx.RequireCaller(l.ctx, l.svcCtx)
	if err != nil {
		return nil, err
	}
	o, err := l.svcCtx.Plugins.Invoke(l.ctx, rpcx.PluginCaller(c), plugin.Invocation{
		Origin: plugin.Origin{TaskID: in.GetOrigin().GetTaskId(), NodeID: in.GetOrigin().GetNodeId()},
		Action: in.Action, Input: in.InputJson, IdemKey: in.IdemKey,
		Object: plugin.Ref{Type: in.GetObject().GetType(), ID: in.GetObject().GetId()}, ExpectRevision: in.ExpectRevision,
	})
	// 业务上不通过不是接口错误：前端把原因显示在表单上，用户改完用同一个界面再提交
	var invalid *plugin.Invalid
	if errors.As(err, &invalid) {
		return &pb.InvokeActionResp{Result: pb.InvokeResult_INVOKE_RESULT_REJECTED, Message: invalid.Msg}, nil
	}
	if err != nil {
		return nil, rpcx.Err(err)
	}
	out := &pb.InvokeActionResp{Result: pb.InvokeResult_INVOKE_RESULT_DONE, Object: rpcx.Object(o.Object)}
	if o.Object != nil && o.Object.NextSyncAt.Valid {
		out.Result = pb.InvokeResult_INVOKE_RESULT_ACCEPTED
	}
	if o.Data != nil {
		if out.DataJson, err = json.Marshal(o.Data); err != nil {
			return nil, rpcx.Err(err)
		}
	}
	return out, nil
}
