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
	ActionClose      = "close"       // 已处理，任务完结
	ActionNoResponse = "no_response" // 无需响应，任务完结
	ActionSnooze     = "snooze"      // 推迟，到期回到待处理并重新通知
	ActionLink       = "link"        // 打开业务系统链接，不改变状态
	ActionEscalate   = "escalate"    // 移到下一个节点
	ActionReturn     = "return"      // 退回上一个节点，原因必填，交给该节点上次的处理人
	ActionTransfer   = "transfer"    // 转交：同一节点内换处理人（认领节点还可以放回待认领）
)

// Actions 是全部动作，按显示顺序排列。
var Actions = []string{ActionClose, ActionNoResponse, ActionSnooze, ActionLink, ActionEscalate, ActionReturn, ActionTransfer}

// Node 是一个人工节点。节点按数组顺序组成升级链，escalate 移到下一个。
type Node struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Assignee Assignee `json:"assignee"`
	Actions  []string `json:"actions"`
	Link     *Link    `json:"link,omitempty"`   // 启用 link 时必填
	Snooze   []string `json:"snooze,omitempty"` // 可选的推迟时长，缺省为 DefaultSnooze
	Lark     bool     `json:"lark,omitempty"`   // 分配到人、转交、推迟到期时私聊处理人（认领节点进入时总是发群）

	Plugins []NodePlugin `json:"plugins,omitempty"` // 节点上启用的插件动作
}

// NodePlugin 是节点上启用的一个插件：开放哪些动作、参数从哪里取、动作完成后任务怎么走。
// 插件与动作是否存在由 internal/plugin 按清单校验，这里只管引用与节点链。
type NodePlugin struct {
	Plugin  string             `json:"plugin"`         // 插件标识，如 gift
	Actions []string           `json:"actions"`        // 动作标识，如 gift.submit
	Bind    map[string]Binding `json:"bind,omitempty"` // 动作参数 → 取值来源，取值在服务端进行
	On      map[string]string  `json:"on,omitempty"`   // 动作结果 → 任务走向（Move*），缺省留在当前节点
}

// 参数的取值来源。
const (
	BindField    = "field"    // 任务业务字段，value 是字段名
	BindConst    = "const"    // 固定值
	BindUser     = "user"     // 当前操作人
	BindTemplate = "template" // 文本模板，{字段名}
)

// Binding 是一个参数的取值方式。单向：只从任务流向插件。
type Binding struct {
	From     string `json:"from"`
	Value    string `json:"value,omitempty"`
	Editable bool   `json:"editable,omitempty"` // true：只作为默认值，用户可以改；缺省为只读，前端改了也不生效
}

// 插件动作完成后任务的走向。
const (
	MoveStay  = "stay"  // 留在当前节点
	MoveNext  = "next"  // 进入下一个节点
	MoveBack  = "back"  // 退回上一个节点
	MoveClose = "close" // 任务完结
)

// PluginAction 报告节点是否启用了某个插件动作，并返回所属的插件配置。
func (n Node) PluginAction(action string) (NodePlugin, bool) {
	for _, p := range n.Plugins {
		for _, a := range p.Actions {
			if a == action {
				return p, true
			}
		}
	}
	return NodePlugin{}, false
}

// UsesPlugin 报告节点是否启用了某个插件的任意动作。
func (n Node) UsesPlugin(key string) bool {
	for _, p := range n.Plugins {
		if p.Plugin == key {
			return true
		}
	}
	return false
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
	AssigneeField    = "field"    // 业务字段里直接写着处理人（如申请人），为空时交给兜底人
)

// 人员池的选择策略。
const (
	StrategyRandom = "random"
)

// Assignee 是节点的分配器。
type Assignee struct {
	Kind     string   `json:"kind"`
	Relation string   `json:"relation,omitempty"` // relation：关系名，如 vip_rm
	Field    string   `json:"field,omitempty"`    // relation：主体字段，如 uid；field：写着处理人的字段
	Fallback string   `json:"fallback,omitempty"` // relation、field：查不到时的兜底人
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

// Prev 返回 id 之前的节点。
func (t *TaskType) Prev(id string) (Node, bool) {
	_, i, ok := t.Node(id)
	if !ok || i < 1 {
		return Node{}, false
	}
	return t.Nodes[i-1], true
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
