package pluginservicelogic

import (
	"context"

	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/rpcx"
	"github.com/alex2025-sh/ai-workbench/app/rpc/internal/svc"
	"github.com/alex2025-sh/ai-workbench/app/rpc/pb"
	"github.com/alex2025-sh/ai-workbench/internal/pkg/cursor"

	"github.com/zeromicro/go-zero/core/logx"
)

type ListObjectsLogic struct {
	ctx    context.Context
	svcCtx *svc.ServiceContext
	logx.Logger
}

func NewListObjectsLogic(ctx context.Context, svcCtx *svc.ServiceContext) *ListObjectsLogic {
	return &ListObjectsLogic{
		ctx:    ctx,
		svcCtx: svcCtx,
		Logger: logx.WithContext(ctx),
	}
}

// 单据列表：我提交的、我审批过的，或某个任务关联的
func (l *ListObjectsLogic) ListObjects(in *pb.ListObjectsReq) (*pb.ListObjectsResp, error) {
	c, err := rpcx.RequireCaller(l.ctx, l.svcCtx)
	if err != nil {
		return nil, err
	}
	var before uint64
	if cur := in.GetPage().GetCursor(); cur != "" {
		keys, err := cursor.Decode(cur, 1)
		if err != nil || keys[0] <= 0 {
			return nil, rpcx.Invalid("bad cursor")
		}
		before = uint64(keys[0])
	}
	limit := cursor.Size(int(in.GetPage().GetPageSize()))
	rows, err := l.svcCtx.Plugins.List(l.ctx, rpcx.PluginCaller(c), in.Scope, in.TaskId, in.PluginKey, before, limit+1)
	if err != nil {
		return nil, rpcx.Err(err)
	}
	out := &pb.ListObjectsResp{}
	if len(rows) > limit {
		rows = rows[:limit]
		out.NextCursor = cursor.Encode(int64(rows[limit-1].Id))
	}
	for _, v := range rows {
		out.Items = append(out.Items, rpcx.Object(v))
	}
	return out, nil
}
