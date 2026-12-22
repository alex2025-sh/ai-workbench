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
	ResolutionClosed     Resolution = "closed"      // 礼物申请：RM 关闭，不申请了
	ResolutionApproved   Resolution = "approved"    // 礼物申请：COE 通过
)

// Task 是任务。任务行就是流程状态的唯一事实来源。
type Task struct {
	ID          int64
	TaskType    string
	TypeVersion int
	BizKey      string
	Tracked     bool            // 跟踪中：key 仍在数据源结果里时不重复创建（含手工完结的任务）
	Fields      json.RawMessage // 业务字段
	Ext         Ext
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
	OriginID   int64    `json:"origin_id,omitempty"`   // 从哪个任务发起
	LinkedIDs  []int64  `json:"linked_ids,omitempty"`  // 从本任务发起的任务，按时间顺序
	Submitters []string `json:"submitters,omitempty"`  // 提交过的人，最后一个是最近一次；他们不能处理后面的节点
	ByAI       bool     `json:"by_ai,omitempty"`       // 由 AI 创建，处理人确认后才提交
	RejectNote string   `json:"reject_note,omitempty"` // 还没有重新提交的驳回原因
	Job        *Job     `json:"job,omitempty"`         // 完结后在外部系统建单的结果
}

// Job 是外部建单的状态与结果。
type Job struct {
	Status string `json:"status"`
	ID     string `json:"id,omitempty"` // 对方返回的单号
	Error  string `json:"error,omitempty"`
	// Uncertain 表示失败时对方没有明确拒绝（一直超时或出错），可能已经建单，重新申请前要先核对。
	Uncertain bool `json:"uncertain,omitempty"`
}

// 建单的状态。
const (
	JobPending   = "pending" // 执行中，含自动重试
	JobSucceeded = "succeeded"
	JobFailed    = "failed" // 对方明确拒绝，或重试次数用完
)

// Submitted 报告用户是否提交过这个任务。
func (e Ext) Submitted(user string) bool { return slices.Contains(e.Submitters, user) }

// clone 返回互不影响的副本。
func (e Ext) clone() Ext {
	e.LinkedIDs, e.Submitters = slices.Clone(e.LinkedIDs), slices.Clone(e.Submitters)
	if e.Job != nil {
		j := *e.Job
		e.Job = &j
	}
	return e
}
