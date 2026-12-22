package gift

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/alex2025-sh/ai-workbench/internal/notify"
)

// VipOps 是建礼物发放任务的接口。
//
// !! 接口约定是假设的，还没有拿到 VipOps 的接口文档。对接时只改这个文件，需要确认：
//   - 地址、鉴权方式、请求字段与单位；
//   - 是否按 Idempotency-Key 去重。不支持的话，超时后不能自动重试，否则可能重复发礼物；
//   - 哪些状态码表示「明确拒绝」，见 Create。
type VipOps struct {
	BaseURL string `json:",optional"` // 为空时不能审批通过
	Token   string `json:",optional"`
}

// 必须远小于 outbox 的租约（2 分钟），否则另一个实例会同时重试。
var client = &http.Client{Timeout: 10 * time.Second}

type job struct {
	UID              string `json:"uid"`
	SiteID           string `json:"site_id"`
	DistributeLogic  string `json:"distribute_logic"`
	GiftSet          string `json:"gift_set"`
	DistributionDate int64  `json:"distribution_date"` // Unix 毫秒
	Remark           string `json:"remark"`
	Applicant        string `json:"applicant"`
	Approver         string `json:"approver"`
}

// refused 是对方看过内容后的明确拒绝，重试也不会成功。内容直接展示给用户。
type refused string

func (r refused) Error() string { return string(r) }
func (refused) Unwrap() error   { return notify.ErrPermanent }

// Create 建单，返回单号。400 / 409 / 422 是明确拒绝；其余失败（网络、超时、5xx、限流、鉴权、看不懂的响应）
// 都算结果未知，用同一个 idemKey 重试。
func (v VipOps) Create(ctx context.Context, idemKey string, j job) (string, error) {
	body, err := json.Marshal(j)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(v.BaseURL, "/")+"/api/v1/gift-jobs", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idemKey)
	if v.Token != "" {
		req.Header.Set("Authorization", "Bearer "+v.Token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("vipops: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", fmt.Errorf("vipops: %w", err)
	}
	var out struct {
		JobID   string `json:"job_id"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &out)
	switch {
	case resp.StatusCode/100 == 2 && out.JobID != "":
		return out.JobID, nil
	case resp.StatusCode == http.StatusBadRequest, resp.StatusCode == http.StatusConflict, resp.StatusCode == http.StatusUnprocessableEntity:
		if out.Message == "" {
			out.Message = resp.Status
		}
		return "", refused(out.Message)
	}
	return "", fmt.Errorf("vipops: unexpected response %s %s", resp.Status, out.Message)
}
