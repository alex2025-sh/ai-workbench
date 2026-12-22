// Package tasktype 是任务类型的配置模型（前后端契约）：数据源 + 业务字段 + 人工节点链 + 卡片。
//
// 结构契约见 api/schema/task_type.schema.json，字段说明见 docs/task-type-spec.md。
// 校验分两层：JSON Schema 管结构（类型、必填、取值范围），Validate 管语义（引用、顺序、唯一性）。
package tasktype

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/alex2025-sh/ai-workbench/internal/pkg/yamljson"
)

// TaskType 是一个任务类型。
type TaskType struct {
	Key         string  `json:"key"`
	Namespace   string  `json:"namespace,omitempty"`
	Name        string  `json:"name"`
	Description string  `json:"description,omitempty"`
	Priority    string  `json:"priority,omitempty"` // P0..P3，默认 P2
	Source      Source  `json:"source"`
	Fields      []Field `json:"fields"`
	Card        Card    `json:"card"`
	Nodes       []Node  `json:"nodes"`
	// OnApproved 只用于审批流：最后一级通过后自动调用的外部接口，如 vipops.create_gift_job（见 internal/callout）。
	OnApproved string `json:"on_approved,omitempty"`
}

// 数据源类型。
const (
	SourceSQL   = "sql"
	SourceAPI   = "api"
	SourceKafka = "kafka"
)

// Source 是任务的来源。SQL 来源由平台按 cron 执行查询；API / Kafka 由业务方按平台协议推送。
// 三种来源的语义相同：某个 key 当前「在」或「不在」待办集合里。
type Source struct {
	Kind       string `json:"kind"`
	Datasource string `json:"datasource,omitempty"` // sql：平台注册的只读连接名
	Schedule   string `json:"schedule,omitempty"`   // sql：5 段 cron
	Timezone   string `json:"timezone,omitempty"`   // sql：cron 的时区，默认 Asia/Shanghai
	Query      string `json:"query,omitempty"`      // sql：单条 SELECT，必须有一列叫 key，结果集就是当前待办
}

// 字段类型。
const (
	FieldText     = "text"
	FieldNumber   = "number"
	FieldMoney    = "money"    // 字符串承载，不经过 float64
	FieldDatetime = "datetime" // Unix 秒、毫秒或 RFC3339
	FieldEnum     = "enum"
)

// 脱敏方式：发往 Lark 与日志时，以及工作台展示时都生效。
const (
	PIIMaskMiddle = "mask_middle"
	PIIHash       = "hash"
	PIIDrop       = "drop"
)

// Field 是一个业务字段。SQL 来源的字段名就是查询结果的列名。
type Field struct {
	Name    string       `json:"name"`
	Label   string       `json:"label,omitempty"` // 缺省时显示字段名
	Type    string       `json:"type,omitempty"`  // 缺省为 text
	PII     string       `json:"pii,omitempty"`
	Options []EnumOption `json:"options,omitempty"` // enum：取值与显示名
	// Required 只用于审批流：提交时必填。
	Required bool `json:"required,omitempty"`
}

// EnumOption 是枚举字段的一个取值。
type EnumOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Card 是任务卡片：标题模板 + KV 列表。工作台、任务详情、Lark 用同一份渲染结果。
// 模板只支持字段占位 {字段名}，{key} 是数据源给出的 key。
type Card struct {
	Title  string   `json:"title"`
	Fields []string `json:"fields,omitempty"` // 字段名，顺序即显示顺序
}

// 节点上可启用的动作。
const (
	ActionClose      = "close"       // 已处理，任务完结；审批流的提交节点上表示不申请了，必须写原因
	ActionNoResponse = "no_response" // 无需响应，任务完结
	ActionSnooze     = "snooze"      // 推迟，到期回到待处理并重新通知
	ActionLink       = "link"        // 打开业务系统链接，不改变状态
	ActionEscalate   = "escalate"    // 移到下一个节点
	ActionTransfer   = "transfer"    // 转交：同一节点内换处理人（认领节点还可以放回待认领）
	ActionCreateTask = "create_task" // 发起一个关联的审批流任务，不改变当前任务的状态

	// 以下只用于审批流（见 TaskType.Approval）。
	ActionSubmit  = "submit"  // 第一个节点：填写内容并提交，进入下一个节点
	ActionApprove = "approve" // 审批节点：通过，进入下一个节点；最后一个节点通过后任务完结
	ActionReject  = "reject"  // 审批节点：驳回，回到第一个节点，由上次提交的人修改后重新提交
)

// Actions 是全部动作，按显示顺序排列。
var Actions = []string{ActionSubmit, ActionApprove, ActionReject, ActionCreateTask,
	ActionClose, ActionNoResponse, ActionSnooze, ActionLink, ActionEscalate, ActionTransfer}

// Node 是一个人工节点。节点按数组顺序组成升级链，escalate 移到下一个。
type Node struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Assignee Assignee `json:"assignee"`
	Actions  []string `json:"actions"`
	Link     *Link    `json:"link,omitempty"`   // 启用 link 时必填
	Snooze   []string `json:"snooze,omitempty"` // 可选的推迟时长，缺省为 DefaultSnooze
	Lark     bool     `json:"lark,omitempty"`   // 分配到人、转交、推迟到期时私聊处理人（认领节点进入时总是发群）
	Create   *Create  `json:"create,omitempty"` // 启用 create_task 时必填
	Plugin   *Plugin  `json:"plugin,omitempty"` // 有需要填写内容或审批的动作时必填：点击按钮打开的前端插件
}

// Create 是 create_task 动作：从当前任务发起一个审批流任务，两个任务互相关联。
type Create struct {
	TaskType string            `json:"task_type"`        // 要创建的任务类型，必须是审批流
	Fields   map[string]string `json:"fields,omitempty"` // 新任务的字段 → 默认值，可用当前任务的字段占位
}

// PluginActions 是在前端插件里完成的动作：任务上只显示一个打开插件的按钮，具体动作由插件调用接口执行。
var PluginActions = []string{ActionSubmit, ActionApprove, ActionReject, ActionCreateTask}

// Plugin 是节点上打开前端插件的按钮。
type Plugin struct {
	Label  string `json:"label"` // 按钮文字，如「申请礼物」
	Launch Launch `json:"launch"`
}

// Launch 是点击按钮时交给前端插件的结构。它是与前端的约定，字段用 camelCase，配置什么就传什么；
// 后端只替换 input 里的字段占位，不解释 requiresAiTarget 与 eventPolicies。
type Launch struct {
	PluginKey        string                 `json:"pluginKey"`       // 如 gift.application
	Input            map[string]any         `json:"input,omitempty"` // mode 与业务透传参数，字符串可用字段占位
	RequiresAITarget bool                   `json:"requiresAiTarget"`
	EventPolicies    map[string]EventPolicy `json:"eventPolicies,omitempty"` // 插件事件（如 submitted）→ 怎么交给 AI 会话
}

// EventPolicy 是插件事件的处理方式。
type EventPolicy struct {
	Mode        string `json:"mode"` // send：直接发给 AI 会话；draft：只填进输入框
	ContextType string `json:"contextType"`
}

// Approval 报告任务类型是否为审批流：第一个节点提交，后面的节点逐级审批。
//
// 审批流的任务本身就是申请记录：字段由提交人填写，审批结束任务就结束。因此它只能由「通过」或提交节点上的 close 完结，
// 不接受数据源的 close，内置动作只能启用 transfer 和 close（见 Check）。
func (t *TaskType) Approval() bool {
	for _, n := range t.Nodes {
		if n.approval() {
			return true
		}
	}
	return false
}

func (n Node) approval() bool {
	return n.Has(ActionSubmit) || n.Has(ActionApprove) || n.Has(ActionReject)
}

// DefaultSnooze 是节点没有配置推迟时长时的选项。
var DefaultSnooze = []string{"1h", "4h", "1d"}

// SnoozeOptions 返回节点可选的推迟时长。
func (n Node) SnoozeOptions() []string {
	if len(n.Snooze) > 0 {
		return n.Snooze
	}
	return DefaultSnooze
}

// Has 报告节点是否启用了某个动作。
func (n Node) Has(action string) bool {
	for _, a := range n.Actions {
		if a == action {
			return true
		}
	}
	return false
}

// 分配器类型。relation、pool 进入节点时直接分配给一个人；claim 进入「待认领」，通知到群，任何人都可以认领。
const (
	AssigneeRelation = "relation" // 按业务关系找到一个人（如 VIP → RM），查不到时交给兜底人
	AssigneePool     = "pool"     // 从一批人中按策略选一个
	AssigneeClaim    = "claim"    // 通知到 Lark 群，打开链接的人自己认领（不限人员），先到先得
)

// 人员池的选择策略。
const (
	StrategyRandom = "random"
)

// Assignee 是节点的分配器。
type Assignee struct {
	Kind     string   `json:"kind"`
	Relation string   `json:"relation,omitempty"` // relation：关系名，如 vip_rm
	Field    string   `json:"field,omitempty"`    // relation：主体字段，如 uid
	Fallback string   `json:"fallback,omitempty"` // relation：查不到时的兜底人
	Users    []string `json:"users,omitempty"`    // pool：候选人
	Strategy string   `json:"strategy,omitempty"` // pool：选择策略，缺省 random
	Chat     string   `json:"chat,omitempty"`     // claim：Lark 群 chat_id
	// RemindAfter 是 claim 节点进入待认领后多久仍无人认领时再提醒一次群，如 2h；缺省不再提醒。
	RemindAfter string `json:"remind_after,omitempty"`
}

// Claim 报告节点是否为认领模式。
func (n Node) Claim() bool { return n.Assignee.Kind == AssigneeClaim }

// Link 是 redirect link 动作的按钮。
type Link struct {
	Label string `json:"label"`
	URL   string `json:"url"` // 可用字段占位
}

// Node 按 id 返回节点及其下标。
func (t *TaskType) Node(id string) (Node, int, bool) {
	for i, n := range t.Nodes {
		if n.ID == id {
			return n, i, true
		}
	}
	return Node{}, -1, false
}

// Next 返回 id 之后的节点。
func (t *TaskType) Next(id string) (Node, bool) {
	_, i, ok := t.Node(id)
	if !ok || i+1 >= len(t.Nodes) {
		return Node{}, false
	}
	return t.Nodes[i+1], true
}

// Field 按名字返回字段定义。
func (t *TaskType) Field(name string) (Field, bool) {
	for _, f := range t.Fields {
		if f.Name == name {
			return f, true
		}
	}
	return Field{}, false
}

// PriorityValue 返回默认优先级的数值（P0 = 0），缺省为 2。
func (t *TaskType) PriorityValue() int {
	switch t.Priority {
	case "P0":
		return 0
	case "P1":
		return 1
	case "P3":
		return 3
	default:
		return 2
	}
}

// Parse 解析任务类型 JSON（未知字段报错）。只做解码，校验见 Validate。
func Parse(raw []byte) (*TaskType, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var t TaskType
	if err := dec.Decode(&t); err != nil {
		return nil, fmt.Errorf("tasktype: %w", err)
	}
	return &t, nil
}

// FromYAML 把 YAML（YAML 1.2 语义）转换为任务类型 JSON。
func FromYAML(raw []byte) ([]byte, error) { return yamljson.Convert(raw) }
