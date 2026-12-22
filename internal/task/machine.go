package task

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/alex2025-sh/ai-workbench/internal/assign"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
)

// 状态转移被拒绝的原因。RPC 层把它们映射为 gRPC 状态码。
var (
	ErrForbidden = errors.New("task: not allowed for the caller")
	ErrState     = errors.New("task: not allowed in the current state")
	ErrStale     = errors.New("task: task changed, reload and retry")
)

// EventKind 是触发状态转移的事件。
type EventKind string

const (
	EvCreate   EventKind = "created"     // 数据源出现新 key
	EvClaim    EventKind = "claimed"     // 认领节点上，有人认领了待认领的任务
	EvStart    EventKind = "started"     // 处理人开始处理
	EvAct      EventKind = "acted"       // 节点动作：close / escalate / submit / approve / create_task ...
	EvTransfer EventKind = "transferred" // 转交：同一节点内换处理人，或放回待认领
	EvWake     EventKind = "woke"        // 推迟到期
	EvRemind   EventKind = "reminded"    // 待认领超过 remind_after，再提醒一次群
	EvGone     EventKind = "gone"        // 数据源里的 key 消失
	EvPriority EventKind = "priority"    // 调整优先级

	// 审批通过后的外部调用，发生在已完结的任务上，只改 ext.callout，不改状态。
	EvCalloutDone  EventKind = "callout_done"
	EvCalloutFail  EventKind = "callout_failed"
	EvCalloutRetry EventKind = "callout_retry" // 审批人或 task.admin 原样重试
)

// Event 是一次状态转移的输入。需要 IO 的部分（下一个节点的处理人）由调用方事先求好放进来，
// Apply 本身不读时钟、不做 IO，可以用表驱动测试覆盖全部组合。
type Event struct {
	Kind       EventKind
	Actor      string // 操作人；系统事件为空
	Now        time.Time
	Action     string        // EvAct：节点动作
	Snooze     time.Duration // EvAct snooze：推迟时长，必须是节点配置的选项之一
	Note       string
	Target     assign.Target // EvCreate、EvAct escalate：进入节点时分配给谁（认领节点为空）
	Assignee   string        // EvTransfer：新处理人；为空表示放回待认领（只限认领节点）
	Priority   TaskPriority  // EvPriority
	Admin      bool          // 操作人有 task.admin 权限
	ExpectNode string        // 非空时要求任务仍在该节点（escalate 的处理人是按这个节点的下一个求出来的）

	Fields        json.RawMessage // EvAct submit：提交的全部字段（已合并、已校验）
	Created       int64           // EvAct create_task：新建的任务
	ExternalID    string          // EvCalloutDone：对方的单号
	Uncertain     bool            // EvCalloutFail：不确定对方是否已经处理，原因在 Note
	ExpectVersion int64           // 非零时要求任务版本没变：审批人看到的内容就是现在的内容
}

// Notify 是一次要发的通知（写入 outbox，提交后投递）。
type Notify struct {
	User string // 私聊处理人
	Chat string // 发到群（认领节点）
}

// Result 是一次转移的结果。
type Result struct {
	Task        Task
	Notify      []Notify
	Participant string // 成为经手人的用户（转走后仍能只读查看）
	Detail      map[string]any
	CardExtra   []tasktype.KV // 附加在通知卡片上的内容，如驳回原因
	Callout     string        // 要执行的外部调用（写入 outbox，提交后执行）
}

// Apply 计算一次状态转移。def 是任务固定的任务类型版本。
func Apply(def *tasktype.TaskType, t *Task, ev Event) (Result, error) {
	if ev.Kind == EvCreate {
		return create(def, t, ev)
	}
	cur := *t
	node, _, ok := def.Node(cur.NodeID)
	if !ok {
		return Result{}, fmt.Errorf("task %d: node %q not in %s@%d", t.ID, cur.NodeID, def.Key, t.TypeVersion)
	}
	if ev.ExpectNode != "" && ev.ExpectNode != cur.NodeID {
		return Result{}, ErrStale
	}
	if ev.ExpectVersion != 0 && ev.ExpectVersion != cur.Version {
		return Result{}, ErrStale
	}
	approval := def.Approval()
	if ev.Kind == EvCalloutDone || ev.Kind == EvCalloutFail || ev.Kind == EvCalloutRetry {
		return callout(&cur, ev)
	}
	if cur.Status.IsTerminal() && ev.Kind != EvGone {
		return Result{}, fmt.Errorf("%w: task is closed", ErrState)
	}
	res := Result{Detail: map[string]any{}}
	switch ev.Kind {
	case EvStart:
		if cur.Status != TaskStatusPending || approval {
			return Result{}, fmt.Errorf("%w: only a pending task can be started", ErrState)
		}
		if cur.AssigneeID != ev.Actor {
			return Result{}, ErrForbidden
		}
		cur.Status = TaskStatusProcessing

	case EvClaim:
		// 先到先得：Store.Do 锁住任务行，后到的人看到的已经不是待认领。
		if cur.Status != TaskStatusUnassigned || !node.Claim() {
			return Result{}, fmt.Errorf("%w: the task has been claimed", ErrState)
		}
		if ev.Actor == "" {
			return Result{}, ErrForbidden
		}
		if err := canReview(node, cur.Ext, ev.Actor); err != nil {
			return Result{}, err
		}
		cur.Status, cur.AssigneeID, cur.RemindAt = TaskStatusPending, ev.Actor, nil

	case EvAct:
		if !node.Has(ev.Action) || ev.Action == tasktype.ActionLink {
			return Result{}, fmt.Errorf("%w: action %q is not enabled on node %s", ErrState, ev.Action, node.ID)
		}
		if cur.AssigneeID == "" || cur.AssigneeID != ev.Actor {
			return Result{}, ErrForbidden // 待认领的任务先认领再处理
		}
		res.Participant = ev.Actor
		res.Detail["action"] = ev.Action
		if ev.Note != "" {
			res.Detail["note"] = ev.Note
		}
		switch ev.Action {
		case tasktype.ActionClose, tasktype.ActionNoResponse:
			r := ResolutionHandled
			if ev.Action == tasktype.ActionNoResponse {
				r = ResolutionNoResponse
			}
			if approval {
				if ev.Note == "" {
					return Result{}, fmt.Errorf("%w: 请填写关闭原因", ErrState)
				}
				r = ResolutionClosed
			}
			closeTask(&cur, r, ev.Now)
		case tasktype.ActionSnooze:
			if !allowedSnooze(node, ev.Snooze) {
				return Result{}, fmt.Errorf("%w: snooze %s is not an option of node %s", ErrState, ev.Snooze, node.ID)
			}
			until := ev.Now.Add(ev.Snooze)
			cur.Status, cur.SnoozeUntil = TaskStatusSnoozed, &until
			res.Detail["snooze_until"] = until.UnixMilli()
		case tasktype.ActionEscalate:
			next, ok := def.Next(node.ID)
			if !ok {
				return Result{}, fmt.Errorf("%w: node %s is the last node", ErrState, node.ID)
			}
			if ev.Target.Assignee == "" && !next.Claim() {
				return Result{}, fmt.Errorf("%w: nobody to escalate to", ErrState)
			}
			res.Notify = enter(&cur, next, ev.Target, ev.Now, res.Detail)
			res.Detail["to_node"] = next.ID
		case tasktype.ActionCreateTask:
			cur.Ext.Links = append(slices.Clone(cur.Ext.Links), Link{TaskID: ev.Created, Rel: RelCreated})
			res.Detail["task_id"] = ev.Created
		default:
			if err := review(def, node, &cur, ev, &res); err != nil {
				return Result{}, err
			}
		}

	case EvWake:
		if cur.Status != TaskStatusSnoozed || cur.SnoozeUntil == nil || ev.Now.Before(*cur.SnoozeUntil) {
			return Result{}, fmt.Errorf("%w: not due", ErrState)
		}
		cur.SnoozeUntil, cur.Status = nil, TaskStatusPending
		if node.Lark && cur.AssigneeID != "" {
			res.Notify = append(res.Notify, Notify{User: cur.AssigneeID})
		}

	case EvRemind:
		if cur.Status != TaskStatusUnassigned || cur.RemindAt == nil || ev.Now.Before(*cur.RemindAt) {
			return Result{}, fmt.Errorf("%w: not due", ErrState)
		}
		cur.RemindAt = nil // 只再提醒一次
		res.Notify = append(res.Notify, Notify{Chat: node.Assignee.Chat})

	case EvGone:
		if approval {
			return Result{}, fmt.Errorf("%w: an approval task cannot be closed by its source", ErrState)
		}
		cur.Tracked = false
		if !cur.Status.IsTerminal() {
			closeTask(&cur, ResolutionAutoClosed, ev.Now)
		}

	case EvTransfer:
		// 当前处理人（节点启用了 transfer）或 task.admin；必须写原因。任务留在当前节点。
		if !ev.Admin && (cur.AssigneeID == "" || cur.AssigneeID != ev.Actor || !node.Has(tasktype.ActionTransfer)) {
			return Result{}, ErrForbidden
		}
		if ev.Note == "" {
			return Result{}, fmt.Errorf("%w: a reason is required", ErrState)
		}
		if ev.Assignee == cur.AssigneeID {
			return Result{}, fmt.Errorf("%w: choose a different assignee", ErrState)
		}
		if ev.Assignee == "" && !node.Claim() {
			return Result{}, fmt.Errorf("%w: only a claim node can be put back for claiming", ErrState)
		}
		if err := canReview(node, cur.Ext, ev.Assignee); err != nil {
			return Result{}, err
		}
		res.Detail["from"], res.Detail["to"], res.Detail["note"] = cur.AssigneeID, ev.Assignee, ev.Note
		if cur.AssigneeID != "" {
			res.Participant = cur.AssigneeID
		}
		cur.SnoozeUntil = nil
		if ev.Assignee == "" {
			// 放回待认领：重新通知群，重新计算再次提醒的时间。
			res.Notify = enter(&cur, node, assign.Target{By: tasktype.AssigneeClaim}, ev.Now, map[string]any{})
		} else {
			cur.AssigneeID, cur.Status, cur.RemindAt = ev.Assignee, TaskStatusPending, nil
			if node.Lark {
				res.Notify = append(res.Notify, Notify{User: ev.Assignee})
			}
		}

	case EvPriority:
		if cur.AssigneeID != ev.Actor && !ev.Admin {
			return Result{}, ErrForbidden
		}
		if !ev.Priority.Valid() {
			return Result{}, fmt.Errorf("%w: invalid priority", ErrState)
		}
		res.Detail["from"], res.Detail["to"] = int(cur.Priority), int(ev.Priority)
		cur.Priority = ev.Priority

	default:
		return Result{}, fmt.Errorf("task: unknown event %q", ev.Kind)
	}
	cur.Version++
	res.Task = cur
	return res, nil
}

// canReview 检查这个人能不能接手审批节点：提交过的人不能审批自己的申请，认领、转交、分配、审批都按它校验。
func canReview(n tasktype.Node, ext Ext, user string) error {
	if user != "" && n.Has(tasktype.ActionApprove) && ext.Submitted(user) {
		return fmt.Errorf("%w: 提交过这个申请的人不能审批", ErrForbidden)
	}
	return nil
}

// review 处理审批流的动作：submit / approve / reject。
func review(def *tasktype.TaskType, node tasktype.Node, cur *Task, ev Event, res *Result) error {
	first := def.Nodes[0]
	advance := func() error {
		next, ok := def.Next(node.ID)
		if !ok {
			return fmt.Errorf("%w: node %s is the last node", ErrState, node.ID)
		}
		if ev.Target.Assignee == "" && !next.Claim() {
			return fmt.Errorf("%w: nobody to assign to", ErrState)
		}
		if err := canReview(next, cur.Ext, ev.Target.Assignee); err != nil {
			return err
		}
		res.Notify = enter(cur, next, ev.Target, ev.Now, res.Detail)
		res.Detail["to_node"] = next.ID
		return nil
	}
	switch ev.Action {
	case tasktype.ActionSubmit:
		cur.Fields = ev.Fields
		cur.Ext.Submitters = append(slices.DeleteFunc(slices.Clone(cur.Ext.Submitters), func(u string) bool { return u == ev.Actor }), ev.Actor)
		return advance()
	case tasktype.ActionApprove:
		if err := canReview(node, cur.Ext, ev.Actor); err != nil {
			return err
		}
		if _, ok := def.Next(node.ID); ok {
			return advance()
		}
		closeTask(cur, ResolutionApproved, ev.Now)
		if def.OnApproved != "" {
			cur.Ext.Callout = &Callout{Name: def.OnApproved, Status: CalloutPending}
			res.Callout = def.OnApproved
		}
		if first.Lark {
			res.Notify = append(res.Notify, Notify{User: lastSubmitter(*cur)})
			res.CardExtra = []tasktype.KV{{Label: "审批结果", Value: "已通过"}}
		}
		return nil
	case tasktype.ActionReject:
		if err := canReview(node, cur.Ext, ev.Actor); err != nil {
			return err
		}
		if ev.Note == "" {
			return fmt.Errorf("%w: a reason is required", ErrState)
		}
		res.Notify = enter(cur, first, assign.Target{Assignee: lastSubmitter(*cur), By: "submitter"}, ev.Now, res.Detail)
		res.Detail["to_node"] = first.ID
		res.CardExtra = []tasktype.KV{{Label: "驳回原因", Value: ev.Note}}
		return nil
	}
	return fmt.Errorf("task: unknown action %q", ev.Action)
}

// callout 处理外部调用的结果与重试。任务已经完结，状态与处理人（最后一级审批人）都不变。
func callout(cur *Task, ev Event) (Result, error) {
	if cur.Ext.Callout == nil {
		return Result{}, fmt.Errorf("%w: the task has no callout", ErrState)
	}
	c := *cur.Ext.Callout
	res := Result{Detail: map[string]any{"callout": c.Name}}
	want := CalloutPending
	if ev.Kind == EvCalloutRetry {
		want = CalloutFailed
	}
	if c.Status != want {
		return Result{}, fmt.Errorf("%w: the callout is %s", ErrState, c.Status)
	}
	switch ev.Kind {
	case EvCalloutDone:
		c = Callout{Name: c.Name, Status: CalloutSucceeded, ExternalID: ev.ExternalID}
		res.Detail["external_id"] = ev.ExternalID
	case EvCalloutFail:
		c = Callout{Name: c.Name, Status: CalloutFailed, Error: ev.Note, Uncertain: ev.Uncertain}
		res.Detail["note"] = ev.Note
		if ev.Uncertain {
			res.Detail["uncertain"] = true
		}
		// 必须有人处理，所以不看节点的 lark 开关，提交人和审批人都通知
		res.Notify = []Notify{{User: lastSubmitter(*cur)}, {User: cur.AssigneeID}}
		res.CardExtra = []tasktype.KV{{Label: "建单结果", Value: "失败：" + ev.Note}}
	case EvCalloutRetry:
		if !ev.Admin && (ev.Actor == "" || ev.Actor != cur.AssigneeID) {
			return Result{}, ErrForbidden
		}
		c = Callout{Name: c.Name, Status: CalloutPending}
		res.Callout = c.Name
	}
	cur.Ext.Callout = &c
	cur.Version++
	res.Task = *cur
	return res, nil
}

func lastSubmitter(t Task) string { return t.Ext.Submitters[len(t.Ext.Submitters)-1] }

func create(def *tasktype.TaskType, t *Task, ev Event) (Result, error) {
	if t == nil || len(def.Nodes) == 0 {
		return Result{}, fmt.Errorf("task: create needs a task and at least one node")
	}
	if ev.Target.Assignee == "" && !def.Nodes[0].Claim() {
		return Result{}, fmt.Errorf("%w: nobody to assign to", ErrState)
	}
	cur := *t
	cur.Tracked = true
	cur.Priority = TaskPriority(def.PriorityValue())
	res := Result{Detail: map[string]any{}}
	res.Notify = enter(&cur, def.Nodes[0], ev.Target, ev.Now, res.Detail)
	if cur.Ext.ByAI {
		res.Detail["by_ai"] = true
	} else if ev.Actor != "" && ev.Actor == cur.AssigneeID {
		res.Notify = nil // 自己刚发起的任务，不用再通知自己
	}
	for _, id := range cur.Ext.LinksOf(RelOrigin) {
		res.Detail["origin_id"] = id
	}
	cur.Version = 1
	res.Task = cur
	return res, nil
}

// enter 让任务进入节点：认领节点进入待认领并通知群；其他节点分配给求好的处理人，节点要求时私聊通知。
func enter(t *Task, n tasktype.Node, to assign.Target, now time.Time, detail map[string]any) []Notify {
	t.NodeID, t.SnoozeUntil, t.RemindAt = n.ID, nil, nil
	if n.Claim() {
		t.Status, t.AssigneeID = TaskStatusUnassigned, ""
		if d, err := tasktype.ParseDuration(n.Assignee.RemindAfter); n.Assignee.RemindAfter != "" && err == nil {
			at := now.Add(d)
			t.RemindAt = &at
		}
		detail["assigned_by"] = tasktype.AssigneeClaim
		return []Notify{{Chat: n.Assignee.Chat}}
	}
	t.Status, t.AssigneeID = TaskStatusPending, to.Assignee
	detail["assignee"], detail["assigned_by"] = to.Assignee, to.By
	if n.Lark {
		return []Notify{{User: to.Assignee}}
	}
	return nil
}

func closeTask(t *Task, r Resolution, now time.Time) {
	t.Status, t.Resolution, t.SnoozeUntil, t.RemindAt = TaskStatusSolved, r, nil, nil
	t.ClosedAt = &now
}

func allowedSnooze(n tasktype.Node, d time.Duration) bool {
	return slices.ContainsFunc(n.SnoozeOptions(), func(s string) bool {
		v, err := tasktype.ParseDuration(s)
		return err == nil && v == d
	})
}
