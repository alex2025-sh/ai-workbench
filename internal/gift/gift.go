// Package gift 是礼物申请：RM 从信号任务发起（或 AI 创建）→ COE 审批 → 自动在 VipOps 建单。
//
// 申请就是一个 vip_gift 任务：内容在 task.fields，提交人、关联任务与建单结果在 task.ext，没有业务表。
// 处理人和卡片由任务类型配置；流程、按钮和校验写在这里，定制的东西不进任务类型的 schema。
//
// 信号任务与礼物任务只互相记录 id，状态互不影响：RM 自己关闭信号任务，建单失败时还能从它重新申请。
package gift

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/alex2025-sh/ai-workbench/internal/assign"
	"github.com/alex2025-sh/ai-workbench/internal/notify"
	"github.com/alex2025-sh/ai-workbench/internal/registry"
	"github.com/alex2025-sh/ai-workbench/internal/task"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
)

// ErrInvalid 表示填写的内容不合法，原因可以直接展示。
var ErrInvalid = errors.New("内容不正确")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// signals 是可以发起礼物申请的信号任务：任务类型 → 带过去的字段（礼物字段 → 信号字段）。
var signals = map[string]map[string]string{
	"vip_moment": {"uid": "uid", "site_id": "site_id", "distribute_logic": "moment"},
}

// JobKind 是建单在 outbox 里的 kind。
const JobKind = "gift_job"

// Service 处理礼物申请。
type Service struct {
	Tasks    *task.Store
	Registry *registry.Registry
	Assign   *assign.Service
	VipOps   VipOps
}

// Button 是任务上打开前端插件的按钮。Launch 的结构是与前端的约定。
type Button struct {
	Label    string
	Launch   Launch
	Disabled string // 非空时不可用
}

// Launch 是点击按钮时交给前端插件的结构。
type Launch struct {
	PluginKey string `json:"pluginKey"`
	// Input 是 mode 与业务透传参数：create（RM 从信号发起）、review（RM 核对或修改）、approve（COE 审批）。
	Input            map[string]any         `json:"input"`
	RequiresAITarget bool                   `json:"requiresAiTarget"`
	EventPolicies    map[string]EventPolicy `json:"eventPolicies"`
}

// EventPolicy 是插件事件怎么交给 AI 对话框：send 直接发送，draft 填进输入框。
type EventPolicy struct {
	Mode        string `json:"mode"`
	ContextType string `json:"contextType"`
}

// Button 返回当前处理人在任务上的礼物按钮；没有时为 nil。调用方已确认调用人是当前处理人且任务未完结。
func (s *Service) Button(ctx context.Context, t *task.Task) (*Button, error) {
	mode, label := "", ""
	vals := tasktype.DecodeValues(t.Fields)
	b := &Button{}
	switch {
	case signals[t.TaskType] != nil:
		mode, label, vals = "create", "申请礼物", prefill(t)
		open, err := s.Tasks.OpenLinked(ctx, t, tasktype.GiftKey)
		if err != nil {
			return nil, err
		}
		if open != nil {
			b.Disabled = "已有进行中的礼物申请，处理完才能再次发起"
		}
	case t.TaskType == tasktype.GiftKey && t.NodeID == tasktype.GiftNodeRM:
		mode, label = "review", "核对并提交"
	case t.TaskType == tasktype.GiftKey && t.NodeID == tasktype.GiftNodeCOE:
		mode, label = "approve", "审批"
	default:
		return nil, nil
	}
	in := map[string]any{"mode": mode}
	for k, v := range vals {
		in[k] = v
	}
	if mode == "review" && t.Ext.RejectNote != "" {
		in["reject_note"] = t.Ext.RejectNote
	}
	b.Label = label
	b.Launch = Launch{PluginKey: "gift.application", Input: in,
		EventPolicies: map[string]EventPolicy{"submitted": {Mode: "send", ContextType: "gift_" + mode + "_context"}}}
	return b, nil
}

// NodeActions 返回流程图上显示的动作：配置里的动作加上由代码处理的提交与审批。
func NodeActions(n tasktype.Node) []string {
	if n.ID == tasktype.GiftNodeRM {
		return append([]string{"submit"}, n.Actions...)
	}
	return append([]string{"approve", "reject"}, n.Actions...)
}

func prefill(t *task.Task) tasktype.Values {
	src, out := tasktype.DecodeValues(t.Fields), tasktype.Values{}
	for to, from := range signals[t.TaskType] {
		if v := src[from]; v != nil {
			out[to] = v
		}
	}
	return out
}

// Submit 提交申请。在信号任务上创建礼物任务并直接交给 COE；在礼物任务上由 RM 修改后（重新）提交。
// byAI 只能用在信号任务上：创建后停在 RM，RM 核对后再提交。
func (s *Service) Submit(ctx context.Context, user string, id int64, raw json.RawMessage, byAI bool, version int64) (*task.Task, error) {
	t, err := s.Tasks.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if t.AssigneeID != user {
		return nil, task.ErrForbidden
	}
	if version == 0 {
		version = t.Version
	}
	signal := signals[t.TaskType] != nil
	if !signal && (t.TaskType != tasktype.GiftKey || t.NodeID != tasktype.GiftNodeRM || byAI) {
		return nil, fmt.Errorf("%w: 这个任务不能提交礼物申请", task.ErrState)
	}

	// 新申请用最新版本的任务类型，已有的用创建时的版本
	var def *tasktype.TaskType
	ver := t.TypeVersion
	vals := tasktype.DecodeValues(t.Fields)
	if signal {
		vals = prefill(t)
		def, ver, err = s.Registry.Latest(ctx, tasktype.GiftKey)
	} else {
		def, err = s.Registry.Load(ctx, t.TaskType, t.TypeVersion)
	}
	if err != nil {
		return nil, err
	}
	if vals, err = merge(def, vals, raw, !byAI); err != nil {
		return nil, err
	}
	fields, err := json.Marshal(vals)
	if err != nil {
		return nil, err
	}

	submit := func(submitters []string) (*task.Event, error) {
		coe, _, _ := def.Node(tasktype.GiftNodeCOE)
		to, err := s.reviewer(ctx, coe, vals, append([]string{user}, submitters...))
		return &task.Event{Kind: task.EvStep, Actor: user, Target: to, Step: &task.Step{Name: "submit", ToNode: coe.ID, Edit: func(t *task.Task) error {
			t.Fields, t.Ext.RejectNote = fields, ""
			t.Ext.Submitters = append(slices.DeleteFunc(t.Ext.Submitters, func(u string) bool { return u == user }), user)
			return nil
		}}}, err
	}
	if !signal {
		ev, err := submit(t.Ext.Submitters)
		if err != nil {
			return nil, err
		}
		ev.ExpectNode, ev.ExpectVersion = tasktype.GiftNodeRM, version
		return s.Tasks.Do(ctx, id, *ev)
	}
	var then *task.Event
	if !byAI {
		if then, err = submit(nil); err != nil {
			return nil, err
		}
	}
	return s.Tasks.CreateFrom(ctx, id,
		task.Event{Kind: task.EvStep, Actor: user, ExpectNode: t.NodeID, Step: &task.Step{Name: "gift_created"}},
		task.CreateCmd{TaskType: def.Key, Version: ver, Fields: fields, Actor: user, Target: assign.Target{Assignee: user, By: "creator"}, Ext: task.Ext{ByAI: byAI}},
		then)
}

// reviewer 选 COE 审批人：提交过这个申请的人不能审批。
func (s *Service) reviewer(ctx context.Context, n tasktype.Node, vals tasktype.Values, submitters []string) (assign.Target, error) {
	n.Assignee.Users = slices.DeleteFunc(slices.Clone(n.Assignee.Users), func(u string) bool { return slices.Contains(submitters, u) })
	if n.Assignee.Kind == tasktype.AssigneePool && len(n.Assignee.Users) == 0 {
		return assign.Target{}, fmt.Errorf("%w: 没有其他 COE 可以审批", task.ErrState)
	}
	to, err := s.Assign.Resolve(ctx, n, vals)
	if err == nil && slices.Contains(submitters, to.Assignee) {
		return assign.Target{}, fmt.Errorf("%w: 没有其他 COE 可以审批", task.ErrState)
	}
	return to, err
}

// Review 是 COE 通过或驳回。version 是 COE 看到的任务版本：驳回后内容可能已经改过，必须确认批的是看到的那一版。
func (s *Service) Review(ctx context.Context, user string, id int64, approve bool, note string, version int64) (*task.Task, error) {
	note = strings.TrimSpace(note)
	switch {
	case version == 0:
		return nil, invalid("expect_version is required")
	case !approve && note == "":
		return nil, invalid("请填写驳回原因")
	case approve && s.VipOps.BaseURL == "":
		return nil, fmt.Errorf("%w: 没有配置 VipOps 地址，不能通过", task.ErrState)
	}
	t, err := s.Tasks.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if t.TaskType != tasktype.GiftKey || t.NodeID != tasktype.GiftNodeCOE {
		return nil, fmt.Errorf("%w: 这个任务不在 COE 审批", task.ErrState)
	}
	applicant := last(t.Ext.Submitters)
	st := &task.Step{Name: "approve", Finish: task.ResolutionApproved, Job: JobKind,
		Edit:      func(t *task.Task) error { t.Ext.Job = &task.Job{Status: task.JobPending}; return nil },
		Notify:    []task.Notify{{User: applicant}},
		CardExtra: []tasktype.KV{{Label: "审批结果", Value: "已通过"}}}
	ev := task.Event{Kind: task.EvStep, Actor: user, Step: st, ExpectNode: tasktype.GiftNodeCOE, ExpectVersion: version}
	if !approve {
		ev.Step = &task.Step{Name: "reject", ToNode: tasktype.GiftNodeRM, Edit: func(t *task.Task) error { t.Ext.RejectNote = note; return nil }, CardExtra: []tasktype.KV{{Label: "驳回原因", Value: note}}}
		ev.Target = assign.Target{Assignee: applicant, By: "submitter"}
	}
	if note != "" {
		ev.Step.Detail = map[string]any{"note": note}
	}
	return s.Tasks.Do(ctx, id, ev)
}

// Run 实现 notify.Job：审批通过后建单。建单成功但没来得及记下结果时会重复执行，由幂等键保证只建一单。
func (s *Service) Run(ctx context.Context, id int64) error {
	t, err := s.Tasks.Get(ctx, id)
	if err != nil {
		return err
	}
	if t.Ext.Job == nil || t.Ext.Job.Status != task.JobPending {
		return nil // 结果已经记下，只是 outbox 还没标记完成
	}
	vals := tasktype.DecodeValues(t.Fields)
	at, _ := tasktype.ParseTime(str(vals["distribution_date"])) // 提交时已校验
	jobID, err := s.VipOps.Create(ctx, fmt.Sprintf("wb-gift-%d", id), job{
		UID: str(vals["uid"]), SiteID: str(vals["site_id"]), DistributeLogic: str(vals["distribute_logic"]), GiftSet: str(vals["gift_set"]),
		DistributionDate: at.UnixMilli(), Remark: str(vals["remark"]), Applicant: last(t.Ext.Submitters), Approver: t.AssigneeID})
	if err != nil {
		return err
	}
	return s.finish(ctx, id, &task.Step{Name: "job_done", Detail: map[string]any{"id": jobID}}, task.Job{Status: task.JobSucceeded, ID: jobID})
}

// GiveUp 实现 notify.Job：记下失败原因，通知 RM 与 COE。
func (s *Service) GiveUp(ctx context.Context, id int64, cause error) error {
	t, err := s.Tasks.Get(ctx, id)
	if err != nil {
		return err
	}
	j := task.Job{Status: task.JobFailed, Error: truncate(cause.Error(), 300), Uncertain: !errors.Is(cause, notify.ErrPermanent)}
	msg := "失败：" + j.Error
	if j.Uncertain {
		msg = "未确认（可能已经建单，重新申请前请先到 VipOps 核对）：" + j.Error
	}
	return s.finish(ctx, id, &task.Step{Name: "job_failed", Detail: map[string]any{"note": j.Error, "uncertain": j.Uncertain},
		Notify: []task.Notify{{User: last(t.Ext.Submitters)}, {User: t.AssigneeID}}, CardExtra: []tasktype.KV{{Label: "VipOps 建单", Value: msg}}}, j)
}

func (s *Service) finish(ctx context.Context, id int64, st *task.Step, j task.Job) error {
	st.System = true
	st.Edit = func(t *task.Task) error {
		if t.Ext.Job == nil || t.Ext.Job.Status != task.JobPending {
			return errRecorded
		}
		t.Ext.Job = &j
		return nil
	}
	_, err := s.Tasks.Do(ctx, id, task.Event{Kind: task.EvStep, Step: st})
	if errors.Is(err, errRecorded) {
		return nil // 另一次执行先记下了结果
	}
	return err
}

var errRecorded = errors.New("gift: the job result is already recorded")

// merge 把填写的内容合并到 cur 上并校验。full 为 false 时允许没填的（AI 创建，由 RM 补齐）。
func merge(def *tasktype.TaskType, cur tasktype.Values, raw json.RawMessage, full bool) (tasktype.Values, error) {
	in := tasktype.Values{}
	if len(raw) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		if err := dec.Decode(&in); err != nil {
			return nil, invalid("内容不是合法的 JSON：%v", err)
		}
	}
	for k, v := range in {
		if !slices.Contains(tasktype.GiftFields, k) {
			return nil, invalid("没有字段 %s", k)
		}
		switch v.(type) {
		case string, json.Number, nil:
			cur[k] = strings.TrimSpace(str(v))
		default:
			return nil, invalid("字段 %s 只能是文本或数字", k)
		}
	}
	for _, name := range tasktype.GiftFields {
		f, _ := def.Field(name)
		s := str(cur[name])
		ok := true
		switch {
		case s == "":
			if full {
				return nil, invalid("请填写「%s」", f.Label)
			}
		case f.Type == tasktype.FieldEnum:
			ok = slices.ContainsFunc(f.Options, func(o tasktype.EnumOption) bool { return o.Value == s })
		case name == "distribution_date":
			_, ok = tasktype.ParseTime(s)
		}
		if !ok {
			return nil, invalid("「%s」的内容不正确：%s", f.Label, s)
		}
	}
	return cur, nil
}

func str(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func last(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[len(s)-1]
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
