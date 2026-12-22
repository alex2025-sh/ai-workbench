// Package plugin 是插件网关：按清单执行动作、在服务端求绑定值、保存单据，并提供通用的「申请 → 审批 → 执行」流程。
//
// 平台只认识清单（Manifest）与两个小接口（Reader、Requester），不认识任何具体业务：
//   - 查询类插件（如 OSOP）：清单 + Reader；
//   - 流程类插件（如礼物）：清单 + Requester，申请单、审批、重提、建单重试、结果查询由本包完成；
//   - 纯界面插件（如 IM）：只有清单，动作由前端组件自己完成。
//
// 接入新业务在仓库根目录的 plugins/ 下加一个目录并登记，不改本包、不加接口、不加表。
package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Phase 是平台统一的单据阶段，取值与 proto 的 Phase 一致。
type Phase int

const (
	PhaseInProgress Phase = 1
	PhaseRejected   Phase = 2
	PhaseSucceeded  Phase = 3
	PhasePartial    Phase = 4
	PhaseFailed     Phase = 5
	PhaseCanceled   Phase = 6
)

var phases = map[string]Phase{"IN_PROGRESS": PhaseInProgress, "REJECTED": PhaseRejected, "SUCCEEDED": PhaseSucceeded,
	"PARTIAL": PhasePartial, "FAILED": PhaseFailed, "CANCELED": PhaseCanceled}

// Open 报告单据是否还有后续动作（进行中，或被驳回等待重提）。
func (p Phase) Open() bool { return p == PhaseInProgress || p == PhaseRejected }

// Outcome 是单据结束时的结果名。发起申请的节点可以在 on 里用它配置来源任务的走向，如 succeeded: close。
func (p Phase) Outcome() string { return phaseOutcomes[p] }

var phaseOutcomes = map[Phase]string{PhaseSucceeded: "succeeded", PhasePartial: "partial", PhaseFailed: "failed", PhaseCanceled: "canceled"}

// PhaseOutcomes 返回全部单据结果名，按阶段顺序（Admin 配置页用）。
func PhaseOutcomes() []string { return []string{"succeeded", "partial", "failed", "canceled"} }

// 动作的风险级别。commit 只能由人在界面上点击，不对 AI 开放。
const (
	RiskRead   = "read"
	RiskCommit = "commit"
)

// 动作可以出现在哪里。
const (
	ExposeTask  = "task"  // 任务按钮，Admin 在节点上启用
	ExposePanel = "panel" // 扩展区内的按钮或组件内部调用
)

// 动作由谁处理。
const (
	HandlerUI       = "ui:open"        // 只打开界面，业务由组件自己的 SDK 完成
	HandlerRead     = "connector:read" // Reader.Read
	HandlerView     = "request:view"   // 打开单据
	HandlerSubmit   = "request:submit" // 新建申请
	HandlerResubmit = "request:resubmit"
	HandlerApprove  = "request:approve"
	HandlerReject   = "request:reject"
	HandlerWithdraw = "request:withdraw"
)

var handlers = []string{HandlerUI, HandlerRead, HandlerView, HandlerSubmit, HandlerResubmit, HandlerApprove, HandlerReject, HandlerWithdraw}

// 申请流程的固定状态；其余状态（如 scheduled、succeeded）由插件在清单里定义、由 Requester.Sync 返回。
const (
	StatusPendingReview    = "pending_review"
	StatusRejected         = "rejected"
	StatusDispatching      = "dispatching"       // 审批通过，正在业务方建单
	StatusDispatchRejected = "dispatch_rejected" // 业务方明确拒绝建单，退回审批人修改
	StatusCanceled         = "canceled"
)

var flowStatuses = []string{StatusPendingReview, StatusRejected, StatusDispatching, StatusDispatchRejected, StatusCanceled}

// Manifest 是插件清单。前端、Admin 配置页与网关共用同一份。
type Manifest struct {
	Key         string          `json:"key"`
	Version     string          `json:"version"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Views       map[string]View `json:"views"`
	Actions     []Action        `json:"actions"`
	Object      *ObjectDef      `json:"object,omitempty"` // 流程类插件的单据
}

// View 是扩展区里的一个界面，由前端同名组件实现。
type View struct {
	Title string `json:"title"`
}

// Action 是插件对外的一个动作。
type Action struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	Risk    string   `json:"risk"`
	Expose  []string `json:"expose"`
	Handler string   `json:"handler"`
	View    string   `json:"view,omitempty"`    // 点击后打开的界面
	Outcome string   `json:"outcome,omitempty"` // 完成后的结果，节点用 on 配置对应的任务走向
	// Permission 是执行这个动作需要的接口级权限（BSP），为空表示不额外要求。只用于通过、驳回：
	// 审批节点通常是群里认领，不限人员，所以「谁有资格审批」要在这里声明。
	Permission string  `json:"permission,omitempty"`
	Params     []Param `json:"params,omitempty"` // 可以由 Admin 绑定的参数
}

// Param 是动作的一个可绑定参数。
type Param struct {
	Name        string `json:"name"`
	Label       string `json:"label"`
	Required    bool   `json:"required,omitempty"` // 必须绑定，否则不能发布
	Description string `json:"description,omitempty"`
}

// ObjectDef 描述申请单。
type ObjectDef struct {
	Type     string            `json:"type"`      // gift_request
	Name     string            `json:"name"`      // 礼物申请
	IDPrefix string            `json:"id_prefix"` // 单号前缀
	Flow     Flow              `json:"flow"`
	Statuses map[string]Status `json:"statuses"`
}

// Flow 指向承载审批的任务类型。审批人、驳回后退给谁都在那个任务类型里配置。
type Flow struct {
	TaskType string `json:"task_type"`
	Start    string `json:"start"` // 提交后进入的节点 id
}

// Status 是单据的业务状态。
type Status struct {
	Label string `json:"label"`
	Phase string `json:"phase"`
}

// Action 按标识返回动作。
func (m *Manifest) Action(key string) (Action, bool) {
	for _, a := range m.Actions {
		if a.Key == key {
			return a, true
		}
	}
	return Action{}, false
}

func (m *Manifest) byHandler(h string) (Action, bool) {
	for _, a := range m.Actions {
		if a.Handler == h {
			return a, true
		}
	}
	return Action{}, false
}

func (m *Manifest) phase(status string) (Phase, error) {
	st, ok := m.Object.Statuses[status]
	if !ok {
		return 0, fmt.Errorf("plugin %s: status %q is not in the manifest", m.Key, status)
	}
	return phases[st.Phase], nil
}

// ParseManifest 解析并校验清单；未知字段报错。
func ParseManifest(raw []byte) (*Manifest, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("plugin manifest: %w", err)
	}
	if m.Key == "" || m.Version == "" || m.Name == "" || len(m.Actions) == 0 {
		return nil, fmt.Errorf("plugin manifest %q: key, version, name and actions are required", m.Key)
	}
	seen := map[string]bool{}
	for _, a := range m.Actions {
		bad := func(format string, args ...any) error {
			return fmt.Errorf("plugin %s: action %s: %s", m.Key, a.Key, fmt.Sprintf(format, args...))
		}
		switch {
		case !strings.HasPrefix(a.Key, m.Key+"."):
			return nil, bad("key must start with %s.", m.Key)
		case seen[a.Key]:
			return nil, bad("duplicate")
		case a.Label == "" || (a.Risk != RiskRead && a.Risk != RiskCommit):
			return nil, bad("label and risk (read / commit) are required")
		case !slices.Contains(handlers, a.Handler):
			return nil, bad("unknown handler %q", a.Handler)
		case len(a.Expose) == 0:
			return nil, bad("expose is required")
		case a.Permission != "" && a.Handler != HandlerApprove && a.Handler != HandlerReject:
			return nil, bad("permission is only supported on %s and %s", HandlerApprove, HandlerReject)
		case strings.HasPrefix(a.Handler, "request:") && m.Object == nil:
			return nil, bad("handler %s needs an object definition", a.Handler)
		case slices.Contains(a.Expose, ExposeTask) && a.View == "":
			return nil, bad("a task action needs a view")
		}
		if _, ok := m.Views[a.View]; a.View != "" && !ok {
			return nil, bad("view %q is not defined", a.View)
		}
		seen[a.Key] = true
	}
	if o := m.Object; o != nil {
		if o.Type == "" || o.IDPrefix == "" || o.Flow.TaskType == "" || o.Flow.Start == "" {
			return nil, fmt.Errorf("plugin %s: object needs type, id_prefix and flow", m.Key)
		}
		for _, s := range flowStatuses {
			if _, ok := o.Statuses[s]; !ok {
				return nil, fmt.Errorf("plugin %s: status %s is required", m.Key, s)
			}
		}
		for k, s := range o.Statuses {
			if _, ok := phases[s.Phase]; !ok || s.Label == "" {
				return nil, fmt.Errorf("plugin %s: status %s needs a label and a known phase", m.Key, k)
			}
		}
	}
	return &m, nil
}

// Plugin 是登记到网关的一个插件：清单 + 可选的业务连接器。
type Plugin struct {
	Manifest  []byte // manifest.json 原文
	Reader    Reader
	Requester Requester
}

// Form 是一份表单内容（JSON 标量、数组与对象）。
type Form map[string]any

// Reader 处理查询类动作（handler = connector:read）。
type Reader interface {
	Read(ctx context.Context, action string, input Form) (any, error)
}

// Requester 把审批通过的申请送到业务方。实现只做字段转换与调用，不管审批、重试与存储。
type Requester interface {
	// Prepare 校验并规整表单，提交、重提与审批通过时各执行一次。用户能改正的问题返回 *Invalid。
	Prepare(ctx context.Context, form Form, now time.Time) (Form, error)
	// TaskFields 返回审批任务的业务字段，字段名与审批任务类型一致。
	TaskFields(r Request) map[string]any
	// Dispatch 在业务方建单，返回外部单号。必须用 Request.ID 做幂等键：超时后会用同一个 ID 重试。
	// 业务方明确拒绝时返回 *Refused；其余错误一律视为结果未知。
	Dispatch(ctx context.Context, r Request) (externalID string, err error)
	// Sync 查询业务方的当前状态。单据建好后立即调用一次，之后按返回的 Next 调用，Next 为零值表示到达终态。
	Sync(ctx context.Context, r Request) (Progress, error)
}

// Repeater 是 Requester 的可选扩展：给出「重复申请」的判断依据。审批时平台列出 since 之后有相同 key 的其他申请，
// 只提示、不拦截，由审批人决定。
type Repeater interface {
	Repeats(form Form, now time.Time) (keys []RepeatKey, since time.Time)
}

// RepeatKey 是一个判断依据，如「某 UID 的某种礼物」。Key 用来匹配，要稳定；Label 只用来展示。
type RepeatKey struct{ Key, Label string }

// Request 是一张申请单的快照。
type Request struct {
	ID         string
	OwnerID    string
	ExternalID string
	Form       Form
	Now        time.Time
}

// Progress 是一次查询的结果。
type Progress struct {
	Status string // 清单里定义的状态
	Result any    // 展示给用户的执行结果
	Next   time.Time
}

// Invalid 是用户可以改正的问题，原样显示在表单上。
type Invalid struct{ Msg string }

func (e *Invalid) Error() string { return e.Msg }

// Invalidf 创建 *Invalid。
func Invalidf(format string, args ...any) error { return &Invalid{Msg: fmt.Sprintf(format, args...)} }

// Refused 是业务方明确的拒绝：没有建单，修改后可以用同一个申请单号再试。
type Refused struct{ Msg string }

func (e *Refused) Error() string { return e.Msg }
