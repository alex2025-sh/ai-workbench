package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/zeromicro/go-zero/core/stores/sqlx"

	"github.com/alex2025-sh/ai-workbench/internal/assign"
	"github.com/alex2025-sh/ai-workbench/internal/model"
	"github.com/alex2025-sh/ai-workbench/internal/notify"
	"github.com/alex2025-sh/ai-workbench/internal/task"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
)

// rule 描述申请流程的一个动作：单据在哪些状态可以做、由谁做、做完到哪个状态。
type rule struct {
	from  []string
	owner bool // true：申请人本人；false：审批任务的当前处理人，且节点启用了该动作
	to    string
	note  bool // 必须写原因
	form  bool // 可以带修改后的表单
}

var rules = map[string]rule{
	HandlerResubmit: {from: []string{StatusRejected}, to: StatusPendingReview, form: true},
	HandlerApprove:  {from: []string{StatusPendingReview, StatusDispatchRejected}, to: StatusDispatching, form: true},
	HandlerReject:   {from: []string{StatusPendingReview, StatusDispatchRejected}, to: StatusRejected, note: true},
	HandlerWithdraw: {from: []string{StatusPendingReview, StatusRejected}, owner: true, to: StatusCanceled},
}

// 后台写入历史的动作。
const (
	sysDispatched = "system.dispatched"
	sysRefused    = "system.refused"
	sysFinished   = "system.finished"
	systemActor   = "system"
)

var systemLabels = map[string]string{sysDispatched: "业务方已建单", sysRefused: "业务方拒绝建单", sysFinished: "执行结束"}

func (s *Service) allowed(r rule, a Action, o *model.PluginObject, flow *source, c Caller) error {
	if !slices.Contains(r.from, o.Status) {
		return fmt.Errorf("%w: the request is %s", task.ErrState, o.Status)
	}
	if r.owner {
		if o.OwnerId != c.User {
			return task.ErrForbidden
		}
		return nil
	}
	if flow == nil {
		return task.ErrForbidden
	}
	if err := flow.handling(c); err != nil {
		return err
	}
	_, err := s.enabled(flow.node, a.Key)
	return err
}

// submit 新建申请：校验 → 一个事务里写来源任务历史、单据、表单版本、审批任务与调用记录。
func (s *Service) submit(ctx context.Context, c Caller, e *entry, a Action, in Invocation, input Form) (uint64, error) {
	src, err := s.source(ctx, in.Origin)
	if err != nil {
		return 0, err
	}
	np, err := s.enabled(src.node, a.Key)
	if err != nil {
		return 0, err
	}
	if err := src.handling(c); err != nil {
		return 0, err
	}
	form, locked := merge(formOf(input), bind(a, np, src.task, c.User))
	if form, err = e.Requester.Prepare(ctx, form, s.Now()); err != nil {
		return 0, upstream(ctx, a.Key, err)
	}
	id := newID(e.m.Object.IDPrefix, s.Now())
	create, err := s.flowTask(ctx, e, Request{ID: id, OwnerID: c.User, Form: form, Now: s.Now()}, id)
	if err != nil {
		return 0, err
	}
	move, err := s.move(ctx, src, np, a)
	if err != nil {
		return 0, err
	}
	move.Actor, move.Object, move.ExpectNode = c.User, id, src.task.NodeID

	obj := &model.PluginObject{PluginKey: e.m.Key, PluginVersion: e.m.Version, ObjectType: e.m.Object.Type, ObjectId: id, OwnerId: c.User,
		Phase: int64(PhaseInProgress), Status: StatusPendingReview, Revision: 1, Version: 1, OriginTaskId: uint64(src.task.ID),
		Data: encode(Data{Form: form, Locked: locked})}
	err = s.tx(ctx, func(ctx context.Context, session sqlx.Session, kick *[]uint64) error {
		// 先锁来源任务：同一个任务上的并发提交在这里排队，后到的会看到已有申请。
		_, ids, err := s.Tasks.DoTx(ctx, session, src.task.ID, move)
		if err != nil {
			return err
		}
		*kick = append(*kick, ids...)
		objects := s.objects.WithSession(session)
		if cur, err := objects.LatestByTask(ctx, e.m.Key, uint64(src.task.ID)); err == nil && Phase(cur.Phase).Open() {
			return Invalidf("这个任务已有进行中的申请 %s", cur.ObjectId)
		} else if err != nil && !errors.Is(err, model.ErrNotFound) {
			return err
		}
		t, ids, err := s.Tasks.CreateTx(ctx, session, *create)
		if err != nil {
			return err
		}
		*kick = append(*kick, ids...)
		obj.FlowTaskId = uint64(t.ID)
		res, err := objects.Insert(ctx, obj)
		if err != nil {
			return err
		}
		pk, err := res.LastInsertId()
		if err != nil {
			return err
		}
		obj.Id = uint64(pk)
		if err := s.addRevision(ctx, session, obj, form, c.User, ""); err != nil {
			return err
		}
		return s.log(ctx, session, obj, in.IdemKey, a.Key, c.User, src.task.ID, in.hash(), resultDone, "")
	})
	return obj.Id, err
}

// decide 执行审批流程上的动作：通过、驳回、重提、撤回。
func (s *Service) decide(ctx context.Context, c Caller, e *entry, a Action, in Invocation, input Form) (uint64, error) {
	r, ok := rules[a.Handler]
	if !ok {
		return 0, fmt.Errorf("%w: %s cannot be invoked", ErrBadInput, a.Key)
	}
	note := strings.TrimSpace(str(input["note"]))
	if r.note && note == "" {
		return 0, Invalidf("请填写原因")
	}
	seen, err := s.find(ctx, in.Object)
	if err != nil {
		return 0, err
	}
	if seen.PluginKey != e.m.Key {
		return 0, fmt.Errorf("%w: object belongs to another plugin", ErrBadInput)
	}
	flow, err := s.source(ctx, Origin{TaskID: int64(seen.FlowTaskId)})
	if err != nil {
		return 0, err
	}
	if err := s.allowed(r, a, seen, flow, c); err != nil {
		return 0, err
	}
	if in.ExpectRevision != seen.Revision {
		return 0, task.ErrStale
	}
	data, err := decodeData(seen)
	if err != nil {
		return 0, err
	}
	form := data.Form
	if r.form {
		if f := formOf(input); len(f) > 0 {
			for _, k := range data.Locked { // 绑定的只读参数以单据为准
				f[k] = data.Form[k]
			}
			form = f
		}
		// 没改内容也要重新校验：审批可能拖过了计划时间，套组也可能下架。
		if form, err = e.Requester.Prepare(ctx, form, s.Now()); err != nil {
			return 0, upstream(ctx, a.Key, err)
		}
	}
	changed := !sameForm(form, data.Form)

	ev := task.Event{Kind: task.EvPlugin, Action: a.Key, Label: a.Label, Actor: c.User, Note: note, Object: seen.ObjectId, ExpectNode: flow.task.NodeID}
	if r.owner {
		ev.System, ev.Move = true, tasktype.MoveClose
	} else {
		np, _ := flow.node.PluginAction(a.Key)
		mv, err := s.move(ctx, flow, np, a)
		if err != nil {
			return 0, err
		}
		ev.Move, ev.Target = mv.Move, mv.Target
	}
	if changed {
		ev.Fields, _ = json.Marshal(e.Requester.TaskFields(Request{ID: seen.ObjectId, OwnerID: seen.OwnerId, Form: form, Now: s.Now()}))
	}
	phase, err := e.m.phase(r.to)
	if err != nil {
		return 0, err
	}
	err = s.tx(ctx, func(ctx context.Context, session sqlx.Session, kick *[]uint64) error {
		objects := s.objects.WithSession(session)
		o, err := objects.FindOneForUpdate(ctx, seen.Id)
		if err != nil {
			return err
		}
		if o.Version != seen.Version { // 读取之后有人先动了
			return task.ErrStale
		}
		_, ids, err := s.Tasks.DoTx(ctx, session, int64(o.FlowTaskId), ev)
		if err != nil {
			return err
		}
		*kick = append(*kick, ids...)
		o.Status, o.Phase, o.LastError, o.SyncAttempts = r.to, int64(phase), "", 0
		o.Version++
		if changed {
			o.Revision++
			if err := s.addRevision(ctx, session, o, form, c.User, a.Label); err != nil {
				return err
			}
		}
		data.Form, data.Note = form, note
		o.Data = encode(data)
		o.NextSyncAt = nullTime(zero)
		result := resultDone
		if r.to == StatusDispatching {
			o.NextSyncAt, result = nullTime(s.Now()), resultAccepted
		}
		if err := objects.Update(ctx, o); err != nil {
			return err
		}
		msg := note
		if changed {
			msg = strings.TrimSpace("修改了申请内容。" + note)
		}
		if err := s.log(ctx, session, o, in.IdemKey, a.Key, c.User, int64(o.FlowTaskId), in.hash(), result, msg); err != nil {
			return err
		}
		if a.Handler == HandlerApprove { // 驳回由审批任务退回给申请人时通知
			title := fmt.Sprintf("%s已通过", e.m.Object.Name)
			if changed {
				title += "，审批人修改了内容"
			}
			return s.notifyOwner(ctx, session, e, o, title, kick)
		}
		return nil
	})
	return seen.Id, err
}

// flowTask 准备审批任务：用审批任务类型的最新版本，从清单指定的节点开始。key 通常是单号。
func (s *Service) flowTask(ctx context.Context, e *entry, r Request, key string) (*task.CreateCmd, error) {
	def, version, err := s.Types.Latest(ctx, e.m.Object.Flow.TaskType)
	if err != nil {
		return nil, fmt.Errorf("审批流程 %s 不可用: %w", e.m.Object.Flow.TaskType, err)
	}
	n, _, ok := def.Node(e.m.Object.Flow.Start)
	if !ok {
		return nil, fmt.Errorf("plugin %s: node %s not in %s", e.m.Key, e.m.Object.Flow.Start, def.Key)
	}
	fields := e.Requester.TaskFields(r)
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	to, err := s.Assign.Resolve(ctx, n, assign.WithKey(tasktype.DecodeValues(raw), key))
	if err != nil {
		return nil, err
	}
	return &task.CreateCmd{TaskType: def.Key, Version: version, Key: key, Fields: raw, Target: to, Node: n.ID}, nil
}

// move 按节点配置算出动作完成后任务的走向与下一个处理人。
func (s *Service) move(ctx context.Context, src *source, np tasktype.NodePlugin, a Action) (task.Event, error) {
	ev := task.Event{Kind: task.EvPlugin, Action: a.Key, Label: a.Label, Move: tasktype.MoveStay}
	if m := np.On[a.Outcome]; a.Outcome != "" && m != "" {
		ev.Move = m
	}
	to, ok := src.def.Next(src.node.ID)
	if ev.Move == tasktype.MoveBack {
		to, ok = src.def.Prev(src.node.ID)
	}
	resolve := func() (assign.Target, error) {
		return s.Assign.Resolve(ctx, to, assign.WithKey(tasktype.DecodeValues(src.task.Fields), src.task.BizKey))
	}
	var err error
	switch {
	case ok && ev.Move == tasktype.MoveNext:
		ev.Target, err = resolve()
	case ok && ev.Move == tasktype.MoveBack: // 与内置「退回」相同：回到该节点上次的处理人
		ev.Target, err = s.Tasks.BackTarget(ctx, src.task, to, resolve)
	}
	return ev, err
}

// tx 执行一个短事务，提交后投递通知。
func (s *Service) tx(ctx context.Context, fn func(ctx context.Context, session sqlx.Session, kick *[]uint64) error) error {
	var kick []uint64
	if err := s.conn.TransactCtx(ctx, func(ctx context.Context, session sqlx.Session) error {
		kick = nil
		return fn(ctx, session, &kick)
	}); err != nil {
		return err
	}
	s.Tasks.Notify.Kick(kick)
	return nil
}

func (s *Service) addRevision(ctx context.Context, session sqlx.Session, o *model.PluginObject, form Form, editor, note string) error {
	_, err := s.revisions.WithSession(session).Insert(ctx, &model.PluginObjectRevision{ObjectPk: o.Id, Revision: o.Revision,
		Form: encode(form), EditorId: editor, Note: note})
	return err
}

func (s *Service) log(ctx context.Context, session sqlx.Session, o *model.PluginObject, idem, action, actor string, taskID int64, hash string, result int, msg string) error {
	_, err := s.invocations.WithSession(session).Insert(ctx, &model.PluginInvocation{IdemKey: idem, Action: action, ActorId: actor,
		TaskId: uint64(taskID), ObjectPk: o.Id, InputHash: hash, Result: int64(result), Message: clip(msg, 500)})
	return err
}

// notifyOwner 把单据进展私聊给申请人，与状态变化在同一个事务里写 outbox。
func (s *Service) notifyOwner(ctx context.Context, session sqlx.Session, e *entry, o *model.PluginObject, title string, kick *[]uint64) error {
	card := tasktype.RenderedCard{Title: title, NodeName: e.m.Name, TaskURL: s.ObjectURL(e.m.Key, o.ObjectId),
		Fields: []tasktype.KV{{Label: "单号", Value: o.ObjectId}, {Label: "状态", Value: e.m.Object.Statuses[o.Status].Label}}}
	ob := s.outbox.WithSession(session)
	key := fmt.Sprintf("plugin:%d:%d", o.Id, o.Version)
	if err := ob.Add(ctx, &model.Outbox{TaskId: o.FlowTaskId, Kind: notify.KindUser, Target: o.OwnerId, Payload: encode(card), IdemKey: key, NextAt: s.Now()}); err != nil {
		return err
	}
	row, err := ob.FindOneByIdemKey(ctx, key)
	if err != nil {
		return err
	}
	*kick = append(*kick, row.Id)
	return nil
}

// formOf 取出输入里的表单部分：{"form": {...}, "note": "..."}。
func formOf(input Form) Form {
	f, _ := input["form"].(map[string]any)
	return Form(f)
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func sameForm(a, b Form) bool {
	var x, y any
	_ = json.Unmarshal([]byte(encode(a)), &x)
	_ = json.Unmarshal([]byte(encode(b)), &y)
	return reflect.DeepEqual(x, y)
}
