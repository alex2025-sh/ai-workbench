// Package gift 把 VIP 礼物接到插件网关：只做字段转换与调用 VipOps，审批、重试、存储都由 internal/plugin 完成。
package gift

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"

	"github.com/alex2025-sh/ai-workbench/internal/plugin"
	"github.com/alex2025-sh/ai-workbench/plugins/gift/pb"
)

//go:embed manifest.json
var manifest []byte

// VipOps 的常量，取值以业务方 proto 为准。
const (
	jobTypeManual  = 1 // 建单接口只接收 manual
	expireAbsolute = 1
	expireRelative = 2
	operator       = "bywork"
	maxUsers       = 10
	pollEvery      = 30 * time.Second // 到了发放时间之后的查询间隔
)

// Sites 是目前有礼物的站点。
var Sites = []string{"EU", "BYBIT"}

// Option 是一个固定选项。
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Logics 是 Distribute Logic 的全部取值。建单接口目前没有对应字段：只保存在申请单里供审批与查询，不传给 VipOps。
// 业务方加了字段后在 Dispatch 里补一行映射即可。
var Logics = []Option{{"birthday", "Birthday Gift"}, {"upgrade", "Upgrade Gift"}, {"welcome", "Welcome Gift"}}

func logicLabel(v string) string {
	for _, o := range Logics {
		if o.Value == v {
			return o.Label
		}
	}
	return ""
}

// New 创建插件。conn 指向 VipOps。
func New(conn grpc.ClientConnInterface) plugin.Plugin {
	c := &connector{api: pb.NewVipOpsServiceClient(conn)}
	return plugin.Plugin{Manifest: manifest, Reader: c, Requester: c}
}

type connector struct{ api pb.VipOpsServiceClient }

// fields 是规整后的表单。时间用毫秒，UID 用字符串，避免前端丢精度。
type fields struct {
	JobName          string   `json:"job_name"`
	SiteID           string   `json:"site_id"`
	GiftSetID        string   `json:"gift_set_id"`
	GiftSetName      string   `json:"gift_set_name"` // 服务端按套组列表填写，不接受前端传值
	DistributeLogic  string   `json:"distribute_logic"`
	UserIDs          []string `json:"user_ids"`
	DistributionDate int64    `json:"distribution_date"`
	ExpireType       int32    `json:"expire_type"`
	ExpireAt         int64    `json:"expire_at,omitempty"`
	ExpireDays       int32    `json:"expire_days,omitempty"`
	Remark           string   `json:"remark"`
}

func decode(f plugin.Form) (fields, error) {
	in := plugin.Form{}
	for k, v := range f {
		in[k] = v
	}
	// 绑定值是一个字符串，可能包含多个 UID
	if s, ok := in["user_ids"].(string); ok {
		in["user_ids"] = strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(", ，;\n\t", r) })
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return fields{}, err
	}
	var out fields
	if err := json.Unmarshal(raw, &out); err != nil {
		return fields{}, plugin.Invalidf("表单格式不正确：%v", err)
	}
	return out, nil
}

// Prepare 实现 plugin.Requester。
func (c *connector) Prepare(ctx context.Context, form plugin.Form, now time.Time) (plugin.Form, error) {
	f, err := decode(form)
	if err != nil {
		return nil, err
	}
	f.JobName, f.Remark = strings.TrimSpace(f.JobName), strings.TrimSpace(f.Remark)
	at := time.UnixMilli(f.DistributionDate)
	switch {
	case f.JobName == "":
		return nil, plugin.Invalidf("请填写任务名称")
	case !slices.Contains(Sites, f.SiteID):
		return nil, plugin.Invalidf("站点只能是 %s", strings.Join(Sites, " 或 "))
	case f.GiftSetID == "":
		return nil, plugin.Invalidf("请选择礼物套组")
	case logicLabel(f.DistributeLogic) == "":
		return nil, plugin.Invalidf("请选择发放逻辑")
	case len(f.UserIDs) == 0 || len(f.UserIDs) > maxUsers:
		return nil, plugin.Invalidf("请填写 1–%d 个 UID", maxUsers)
	case f.Remark == "":
		return nil, plugin.Invalidf("请填写申请原因")
	case !at.After(now):
		return nil, plugin.Invalidf("计划发放时间已过，请调整后再提交")
	}
	seen := map[string]bool{}
	for _, u := range f.UserIDs {
		if n, err := strconv.ParseInt(u, 10, 64); err != nil || n <= 0 {
			return nil, plugin.Invalidf("UID %s 格式不正确", u)
		}
		if seen[u] {
			return nil, plugin.Invalidf("UID %s 重复", u)
		}
		seen[u] = true
	}
	switch f.ExpireType {
	case expireAbsolute:
		f.ExpireDays = 0
		if f.ExpireAt <= f.DistributionDate {
			return nil, plugin.Invalidf("过期时间必须晚于计划发放时间")
		}
	case expireRelative:
		f.ExpireAt = 0
		if f.ExpireDays <= 0 {
			return nil, plugin.Invalidf("有效天数必须是正整数")
		}
	default:
		return nil, plugin.Invalidf("请选择过期方式")
	}
	// 套组必须属于所选站点；名称以 VipOps 为准
	sets, err := c.giftSets(ctx, f.SiteID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(sets, func(s GiftSet) bool { return s.ID == f.GiftSetID })
	if i < 0 {
		return nil, plugin.Invalidf("站点 %s 没有礼物套组 %s，请重新选择", f.SiteID, f.GiftSetID)
	}
	f.GiftSetName = sets[i].Name
	raw, _ := json.Marshal(f)
	var out plugin.Form
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	return out, dec.Decode(&out)
}

// TaskFields 实现 plugin.Requester：字段与 examples/task_types/vip_gift_request.yaml 一致。
func (c *connector) TaskFields(r plugin.Request) map[string]any {
	f, _ := decode(r.Form)
	return map[string]any{"request_id": r.ID, "applicant": r.OwnerID, "job_name": f.JobName, "uids": strings.Join(f.UserIDs, "、"),
		"site_id": f.SiteID, "gift_set_name": f.GiftSetName, "distribute_logic": logicLabel(f.DistributeLogic), "distribution_date": strconv.FormatInt(f.DistributionDate, 10), "remark": f.Remark}
}

// Repeats 实现 plugin.Repeater：同一 UID 在 12 个月内申请过同一种礼物（发放逻辑相同）算重复。
func (c *connector) Repeats(form plugin.Form, now time.Time) ([]plugin.RepeatKey, time.Time) {
	f, err := decode(form)
	if err != nil {
		return nil, now
	}
	keys := make([]plugin.RepeatKey, 0, len(f.UserIDs))
	for _, u := range f.UserIDs {
		keys = append(keys, plugin.RepeatKey{Key: f.DistributeLogic + ":" + u, Label: logicLabel(f.DistributeLogic) + " · UID " + u})
	}
	return keys, now.AddDate(-1, 0, 0)
}

// Dispatch 实现 plugin.Requester。申请单号就是 VipOps 的幂等键。
func (c *connector) Dispatch(ctx context.Context, r plugin.Request) (string, error) {
	f, err := decode(r.Form)
	if err != nil {
		return "", err
	}
	req := &pb.CreateGiftDistributionRequest{ApprovalRequestId: r.ID, JobName: f.JobName, JobType: jobTypeManual, GiftSetLogicalId: f.GiftSetID,
		DistributionDate: f.DistributionDate / 1000, Remark: f.Remark, ExpireType: f.ExpireType, ExpireAt: f.ExpireAt / 1000,
		ExpireTtlDays: f.ExpireDays, Operator: operator, SiteId: f.SiteID}
	for _, u := range f.UserIDs {
		n, err := strconv.ParseInt(u, 10, 64)
		if err != nil {
			return "", err
		}
		req.UserId = append(req.UserId, n)
	}
	resp, err := c.api.CreateGiftDistribution(ctx, req)
	if err != nil {
		return "", err // 超时、断连：不知道有没有建成，用同一个单号重试
	}
	if resp.RetCode != 0 {
		return "", &plugin.Refused{Msg: fmt.Sprintf("%s（%d）", resp.RetMsg, resp.RetCode)}
	}
	if resp.JobId <= 0 {
		return "", errors.New("vipops: ret_code=0 without job_id")
	}
	return strconv.FormatInt(resp.JobId, 10), nil
}

// UserResult 是一个 UID 的发放结果。
type UserResult struct {
	UID    string `json:"uid"`
	Status string `json:"status"` // pending / done / failed
	Reason string `json:"reason,omitempty"`
}

// Sync 实现 plugin.Requester。VipOps 没有状态通知：到发放时间再查，之后每 30 秒一次，直到每个 UID 都有结果。
// job_status 的取值还没有确认，这里按逐 UID 状态汇总。
func (c *connector) Sync(ctx context.Context, r plugin.Request) (plugin.Progress, error) {
	f, err := decode(r.Form)
	if err != nil {
		return plugin.Progress{}, err
	}
	job, err := strconv.ParseInt(r.ExternalID, 10, 64)
	if err != nil {
		return plugin.Progress{}, err
	}
	resp, err := c.api.QueryGiftDistributionDetail(ctx, &pb.QueryGiftDistributionDetailRequest{JobId: job, Page: 1, PageSize: 50})
	if err != nil {
		return plugin.Progress{}, err
	}
	if resp.RetCode != 0 {
		return plugin.Progress{}, fmt.Errorf("vipops: query job %d: %d %s", job, resp.RetCode, resp.RetMsg)
	}
	if len(resp.UserDetail) != len(f.UserIDs) {
		return plugin.Progress{}, fmt.Errorf("vipops: job %d has %d users, want %d", job, len(resp.UserDetail), len(f.UserIDs))
	}
	var users []UserResult
	done, failed := 0, 0
	for _, d := range resp.UserDetail {
		u := UserResult{UID: strconv.FormatInt(d.UserId, 10), Reason: d.Reason}
		switch d.Status {
		case 0:
			u.Status = "pending"
		case 1:
			u.Status = "done"
			done++
		case 2:
			u.Status = "failed"
			failed++
		default:
			return plugin.Progress{}, fmt.Errorf("vipops: unknown user status %d", d.Status)
		}
		users = append(users, u)
	}
	p := plugin.Progress{Result: map[string]any{"job_id": r.ExternalID, "users": users}}
	switch {
	case done+failed < len(users):
		p.Status, p.Next = "scheduled", r.Now.Add(pollEvery)
		if at := time.UnixMilli(f.DistributionDate); at.After(p.Next) {
			p.Next = at
		}
	case failed == 0:
		p.Status = "succeeded"
	case done == 0:
		p.Status = "failed"
	default:
		p.Status = "partial"
	}
	return p, nil
}

// GiftSet 是一个可选套组。
type GiftSet struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Read 实现 plugin.Reader：gift.options 返回站点、发放逻辑与该站点的套组。
func (c *connector) Read(ctx context.Context, action string, in plugin.Form) (any, error) {
	if action != "gift.options" {
		return nil, fmt.Errorf("gift: unknown action %s", action)
	}
	out := map[string]any{"sites": Sites, "gift_sets": []GiftSet{}, "logics": Logics}
	site, _ := in["site_id"].(string)
	if site == "" {
		return out, nil
	}
	if !slices.Contains(Sites, site) {
		return nil, plugin.Invalidf("站点只能是 %s", strings.Join(Sites, " 或 "))
	}
	sets, err := c.giftSets(ctx, site)
	if err != nil {
		return nil, err
	}
	out["gift_sets"] = sets
	return out, nil
}

// giftSets 取站点的全部套组，按页读取。站点总是明确传给 VipOps，不依赖「省略 = 非 EU」的约定。
func (c *connector) giftSets(ctx context.Context, site string) ([]GiftSet, error) {
	const size = 1000
	out := []GiftSet{}
	for page := int32(1); ; page++ {
		resp, err := c.api.ListGiftSets(ctx, &pb.ListGiftSetsRequest{Page: page, PageSize: size, SiteId: &site})
		if err != nil {
			return nil, fmt.Errorf("vipops: list gift sets: %w", err)
		}
		if resp.RetCode != 0 {
			return nil, fmt.Errorf("vipops: list gift sets: %d %s", resp.RetCode, resp.RetMsg)
		}
		for _, i := range resp.Items {
			out = append(out, GiftSet{ID: i.GiftSetLogicalId, Name: i.GiftSetName})
		}
		if len(resp.Items) == 0 || len(out) >= int(resp.Total) {
			return out, nil
		}
	}
}
