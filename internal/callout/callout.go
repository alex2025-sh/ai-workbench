// Package callout 执行审批通过后的外部调用（任务类型的 on_approved）。
//
// 审批通过时，任务完结与一条 outbox 记录在同一个事务里写入；提交后立即执行，失败由 ticker 退避重试（规则见 internal/notify）。
// 结果写在 task.ext.callout。平台只认识名字，请求怎么拼、错误怎么解释都在各业务系统的适配器里（integrations/）。
package callout

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/alex2025-sh/ai-workbench/internal/notify"
	"github.com/alex2025-sh/ai-workbench/internal/task"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
)

// Request 是一次外部调用的输入。
type Request struct {
	// IdemKey 同一个任务的所有自动重试与手动重试都相同，对方据此保证只处理一次。
	IdemKey   string
	Values    tasktype.Values
	Submitter string
	Approver  string
}

// Callout 是一个可以在审批通过后调用的外部接口。
type Callout interface {
	// Name 是任务类型里引用的名字，如 vipops.create_gift_job。
	Name() string
	// Label 是给人看的名字，如「VipOps 建单」。
	Label() string
	// Fields 是需要的字段，发布任务类型时检查它们存在且必填。
	Fields() []string
	// Call 执行一次，返回对方的单号。对方明确拒绝时返回 Refused；其余错误视为结果未知，会用同一个 IdemKey 重试。
	Call(ctx context.Context, r Request) (externalID string, err error)
}

// Refused 表示对方明确拒绝，重试也不会成功。reason 会直接展示给用户。
func Refused(reason string) error { return refused(reason) }

type refused string

func (r refused) Error() string { return string(r) }
func (refused) Unwrap() error   { return notify.ErrPermanent }

// Registry 是已注册的外部接口。
type Registry map[string]Callout

// Register 注册外部接口。
func (r Registry) Register(c Callout) { r[c.Name()] = c }

// Names 返回全部名字，已排序。
func (r Registry) Names() []string {
	out := make([]string, 0, len(r))
	for n := range r {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// Label 返回给人看的名字；没有注册（已下线）时返回名字本身。
func (r Registry) Label(name string) string {
	if c, ok := r[name]; ok {
		return c.Label()
	}
	return name
}

// Runner 实现 notify.Callouts。
type Runner struct {
	Registry Registry
	Tasks    *task.Store
}

// Run 实现 notify.Callouts。调用成功但没来得及记下结果时会重复执行，由 IdemKey 保证对方只处理一次。
func (r *Runner) Run(ctx context.Context, taskID int64, name string) error {
	t, err := r.Tasks.Get(ctx, taskID)
	if err != nil {
		return err
	}
	if t.Ext.Callout == nil || t.Ext.Callout.Status != task.CalloutPending {
		return nil // 结果已经记下，只是 outbox 还没标记完成
	}
	c, ok := r.Registry[name]
	if !ok {
		return fmt.Errorf("callout: %s is not registered", name) // 可能是配置还没更新，继续重试
	}
	req := Request{IdemKey: fmt.Sprintf("wb-task-%d", t.ID), Values: tasktype.DecodeValues(t.Fields), Approver: t.AssigneeID}
	if n := len(t.Ext.Submitters); n > 0 {
		req.Submitter = t.Ext.Submitters[n-1]
	}
	id, err := c.Call(ctx, req)
	if err != nil {
		return err
	}
	_, err = r.Tasks.Do(ctx, taskID, task.Event{Kind: task.EvCalloutDone, ExternalID: id})
	return ignoreState(err)
}

// GiveUp 实现 notify.Callouts。
func (r *Runner) GiveUp(ctx context.Context, taskID int64, cause error) error {
	ev := task.Event{Kind: task.EvCalloutFail, Note: reason(cause), Uncertain: !errors.Is(cause, notify.ErrPermanent)}
	_, err := r.Tasks.Do(ctx, taskID, ev)
	return ignoreState(err)
}

// ignoreState 忽略「结果已经记下」：另一次执行先完成了。
func ignoreState(err error) error {
	if errors.Is(err, task.ErrState) {
		return nil
	}
	return err
}

func reason(err error) string {
	r := []rune(err.Error())
	if len(r) > 300 {
		r = append(r[:300], '…')
	}
	return string(r)
}
