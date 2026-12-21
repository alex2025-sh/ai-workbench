// Package mock 是内存版 VipOps，只用于本地开发与测试。行为由表单内容触发，便于演示异常：
//
//   - 申请原因含「超时」：第一次建单其实成功了，但响应丢失。重试必须拿回同一个 job_id；
//   - 申请原因含「拒绝」：明确拒绝建单（套组库存不足）；
//   - UID 以 04 结尾：该 UID 发放失败。
package mock

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/alex2025-sh/ai-workbench/plugins/gift/pb"
)

var sets = []*pb.GiftSetOption{
	{GiftSetLogicalId: "000123", GiftSetName: "生日礼盒 A（示例）", SiteId: "BYBIT"},
	{GiftSetLogicalId: "000124", GiftSetName: "升级礼盒 S（示例）", SiteId: "BYBIT"},
	{GiftSetLogicalId: "000130", GiftSetName: "挽留关怀礼（示例）", SiteId: "BYBIT"},
	{GiftSetLogicalId: "000201", GiftSetName: "EU 生日礼盒（示例）", SiteId: "EU"},
	{GiftSetLogicalId: "000202", GiftSetName: "EU 关怀礼（示例）", SiteId: "EU"},
}

type job struct {
	id  int64
	req *pb.CreateGiftDistributionRequest
}

// Server 实现 VipOpsService。
type Server struct {
	pb.UnimplementedVipOpsServiceServer
	Now    func() time.Time
	Settle time.Duration // 到发放时间后多久出结果

	mu      sync.Mutex
	jobs    map[string]*job // approval_request_id → 任务
	byID    map[int64]*job
	calls   int
	queries int
}

// New 创建 Server。
func New(now func() time.Time, settle time.Duration) *Server {
	return &Server{Now: now, Settle: settle, jobs: map[string]*job{}, byID: map[int64]*job{}}
}

// Stats 返回建单接口被调用的次数与实际建成的任务数。
func (s *Server) Stats() (calls, jobs int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, len(s.jobs)
}

// Queries 返回查询发放结果接口被调用的次数。
func (s *Server) Queries() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queries
}

// ListGiftSets 实现 VipOpsService。省略站点时返回非 EU 的套组。
func (s *Server) ListGiftSets(_ context.Context, in *pb.ListGiftSetsRequest) (*pb.ListGiftSetsResponse, error) {
	out := &pb.ListGiftSetsResponse{Page: max(in.Page, 1), PageSize: in.PageSize}
	if out.PageSize == 0 {
		out.PageSize = 100
	}
	var all []*pb.GiftSetOption
	for _, g := range sets {
		if (in.SiteId == nil && g.SiteId != "EU") || (in.SiteId != nil && g.SiteId == *in.SiteId) {
			all = append(all, g)
		}
	}
	out.Total = int32(len(all))
	from := min(int(out.Page-1)*int(out.PageSize), len(all))
	out.Items = all[from:min(from+int(out.PageSize), len(all))]
	return out, nil
}

// CreateGiftDistribution 实现 VipOpsService：approval_request_id 幂等。
func (s *Server) CreateGiftDistribution(_ context.Context, in *pb.CreateGiftDistributionRequest) (*pb.CreateGiftDistributionResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	refuse := func(code int32, msg string) (*pb.CreateGiftDistributionResponse, error) {
		return &pb.CreateGiftDistributionResponse{RetCode: code, RetMsg: msg}, nil
	}
	if j := s.jobs[in.ApprovalRequestId]; j != nil {
		if !proto.Equal(j.req, in) {
			return refuse(4009, "同一申请 ID 的内容不一致")
		}
		return &pb.CreateGiftDistributionResponse{JobId: j.id}, nil
	}
	switch {
	case in.ApprovalRequestId == "" || in.JobType != 1 || in.Operator != "bywork" || in.JobName == "" || len(in.UserId) == 0 || len(in.UserId) > 10:
		return refuse(4000, "参数不正确")
	case in.DistributionDate <= s.Now().Unix():
		return refuse(4002, "计划发放时间已过")
	case strings.Contains(in.Remark, "拒绝"):
		return refuse(4001, "套组库存不足")
	}
	j := &job{id: 880000 + int64(len(s.jobs)) + 1, req: proto.Clone(in).(*pb.CreateGiftDistributionRequest)}
	s.jobs[in.ApprovalRequestId], s.byID[j.id] = j, j
	if strings.Contains(in.Remark, "超时") {
		return nil, status.Error(codes.DeadlineExceeded, "mock: job created, response lost")
	}
	return &pb.CreateGiftDistributionResponse{JobId: j.id}, nil
}

// QueryGiftDistributionDetail 实现 VipOpsService。
func (s *Server) QueryGiftDistributionDetail(_ context.Context, in *pb.QueryGiftDistributionDetailRequest) (*pb.QueryGiftDistributionDetailResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queries++
	j := s.byID[in.JobId]
	if j == nil {
		return &pb.QueryGiftDistributionDetailResponse{RetCode: 4004, RetMsg: "任务不存在"}, nil
	}
	finished := !s.Now().Before(time.Unix(j.req.DistributionDate, 0).Add(s.Settle))
	out := &pb.QueryGiftDistributionDetailResponse{JobId: j.id, Page: 1, PageSize: in.PageSize, Total: int32(len(j.req.UserId))}
	for _, u := range j.req.UserId {
		d := &pb.DistributionUserDetail{UserId: u}
		switch {
		case !finished:
		case strings.HasSuffix(fmt.Sprint(u), "04"):
			d.Status, d.Reason = 2, "账户受限，无法发放"
		default:
			d.Status = 1
		}
		out.UserDetail = append(out.UserDetail, d)
	}
	return out, nil
}
