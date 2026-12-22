// Package vipops 是 VipOps 的适配器：礼物申请通过后建发放任务。
//
// !! 接口约定是假设的，还没有拿到 VipOps 的接口文档。对接时只改这个包，需要确认：
//   - 地址、鉴权方式、请求字段与单位；
//   - 是否按 Idempotency-Key 去重。不支持的话，超时后不能自动重试，否则可能重复发礼物；
//   - 哪些状态码表示「明确拒绝」，见 Call。
package vipops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/alex2025-sh/ai-workbench/internal/callout"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
)

// Config 是 VipOps 的地址与鉴权。BaseURL 为空时不注册，引用它的任务类型不能发布。
type Config struct {
	BaseURL string `json:",optional"`
	Token   string `json:",optional"`
}

// timeout 必须远小于 outbox 的租约（2 分钟），否则另一个实例会同时重试。
const timeout = 10 * time.Second

// CreateGiftJob 建一个礼物发放任务。
type CreateGiftJob struct {
	Config
	HTTP *http.Client
}

// NewCreateGiftJob 创建适配器。
func NewCreateGiftJob(c Config) *CreateGiftJob {
	return &CreateGiftJob{Config: c, HTTP: &http.Client{Timeout: timeout}}
}

// Name 实现 callout.Callout。
func (*CreateGiftJob) Name() string { return "vipops.create_gift_job" }

// Label 实现 callout.Callout。
func (*CreateGiftJob) Label() string { return "VipOps 建单" }

// Fields 实现 callout.Callout。
func (*CreateGiftJob) Fields() []string {
	return []string{"uid", "site_id", "distribute_logic", "gift_set", "distribution_date", "remark"}
}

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

// Call 实现 callout.Callout。400 / 409 / 422 是对方看过内容后的明确拒绝；
// 其余失败（网络、超时、5xx、限流、鉴权、看不懂的响应）都用同一个幂等键重试。
func (c *CreateGiftJob) Call(ctx context.Context, r callout.Request) (string, error) {
	str := func(k string) string {
		if v := r.Values[k]; v != nil {
			return fmt.Sprint(v)
		}
		return ""
	}
	at, ok := tasktype.ParseTime(str("distribution_date"))
	if !ok {
		return "", callout.Refused("计划发放时间不正确：" + str("distribution_date"))
	}
	body, err := json.Marshal(job{UID: str("uid"), SiteID: str("site_id"), DistributeLogic: str("distribute_logic"), GiftSet: str("gift_set"),
		DistributionDate: at.UnixMilli(), Remark: str("remark"), Applicant: r.Submitter, Approver: r.Approver})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(c.BaseURL, "/")+"/api/v1/gift-jobs", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", r.IdemKey)
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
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
		return "", callout.Refused(out.Message)
	}
	return "", fmt.Errorf("vipops: unexpected response %s %s", resp.Status, out.Message)
}
