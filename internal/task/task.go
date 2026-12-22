package task

import (
	"encoding/json"
	"slices"
	"time"
)

// Resolution 是任务完结时的结果。
type Resolution string

const (
	ResolutionHandled    Resolution = "handled"     // close：已处理
	ResolutionNoResponse Resolution = "no_response" // no_response：无需响应 / 不再跟进
	ResolutionAutoClosed Resolution = "auto_closed" // 数据源里的 key 消失
	ResolutionApproved   Resolution = "approved"    // 审批流：最后一级通过
	ResolutionClosed     Resolution = "closed"      // 审批流：处理人在提交节点关闭，不申请了
)

// Task 是任务。任务行就是流程状态的唯一事实来源。
type Task struct {
	ID          int64
	TaskType    string
	TypeVersion int
	BizKey      string
	Tracked     bool            // 跟踪中：key 仍在数据源结果里时不重复创建（含手工完结的任务）
	Fields      json.RawMessage // 业务字段
	Ext         Ext             // 扩展信息：关联任务、提交人
	NodeID      string
	Status      TaskStatus
	Priority    TaskPriority
	AssigneeID  string
	SnoozeUntil *time.Time
	RemindAt    *time.Time // 待认领时再次提醒群的时间
	Resolution  Resolution
	SourceAt    int64
	Version     int64
	ClosedAt    *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Ext 是任务的扩展信息（task.ext），只放不参与查询的内容。
type Ext struct {
	Links      []Link   `json:"links,omitempty"`      // 关联任务，两边都记
	Submitters []string `json:"submitters,omitempty"` // 审批流：提交过的人，最后一个是最近一次；他们不能审批
	ByAI       bool     `json:"by_ai,omitempty"`      // 由 AI 代为创建，处理人确认后才提交
	Callout    *Callout `json:"callout,omitempty"`    // 审批通过后的外部调用
}

// Callout 是审批通过后外部调用的状态与结果。
type Callout struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	ExternalID string `json:"external_id,omitempty"` // 对方返回的单号
	Error      string `json:"error,omitempty"`
	// Uncertain 只在失败时有意义：对方没有明确拒绝（一直超时或出错），事情可能已经做成了，重新申请前要先核对。
	Uncertain bool `json:"uncertain,omitempty"`
}

// 外部调用的状态。
const (
	CalloutPending   = "pending"   // 执行中，含自动重试
	CalloutSucceeded = "succeeded" // 成功
	CalloutFailed    = "failed"    // 对方明确拒绝，或重试次数用完
)

// Link 是一个关联任务。关联只用于展示和跳转，两个任务的状态互不影响。
type Link struct {
	TaskID int64  `json:"task_id"`
	Rel    string `json:"rel"`
}

// 关联关系，从持有它的任务看。
const (
	RelOrigin  = "origin"  // 我是从它发起的
	RelCreated = "created" // 它是从我发起的
)

// Submitted 报告用户是否提交过这个任务。
func (e Ext) Submitted(user string) bool { return slices.Contains(e.Submitters, user) }

// LinksOf 返回某种关系的关联任务 id。
func (e Ext) LinksOf(rel string) []int64 {
	var out []int64
	for _, l := range e.Links {
		if l.Rel == rel {
			out = append(out, l.TaskID)
		}
	}
	return out
}
