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

// actor 是申请流程上一个动作由谁来做。
type actor int

const (
	byFlow          actor = iota // 审批任务的当前处理人，且节点启用了该动作
	byOrigin                     // 发起申请的任务的当前处理人：驳回后回到原任务里修改重提
	byOwnerOrOrigin              // 申请人本人，或发起申请的任务的当前处理人
)

// rule 描述申请流程的一个动作：单据在哪些状态可以做、由谁做、做完到哪个状态。
type rule struct {
	from []string
	by   actor
	to   string
	note bool // 必须写原因
	form bool // 可以带修改后的表单
}

var rules = map[string]rule{
	HandlerResubmit: {from: []string{StatusRejected}, by: byOrigin, to: StatusPendingReview, form: true},
	HandlerApprove:  {from: []string{StatusPendingReview, StatusDispatchRejected}, by: byFlow, to: StatusDispatching, form: true},
	HandlerReject:   {from: []string{StatusPendingReview, StatusDispatchRejected}, by: byFlow, to: StatusRejected, note: true},
	HandlerWithdraw: {from: []string{StatusPendingReview, StatusRejected}, by: byOwnerOrOrigin, to: StatusCanceled},
}

// 后台写入历史的动作。
const (
	sysDispatched = "system.dispatched"
	sysRefused    = "system.refused"
	sysFinished   = "system.finished"
	systemActor   = "system"
)

var systemLabels = map[string]string{sysDispatched: "业务方已建单", sysRefused: "业务方拒绝建单", sysFinished: "执行结束"}

func (s *Service) allowed(ctx context.Context, r rule, a Action, o *model.PluginObject, flow, origin *source, c Caller) error {
	if !slices.Contains(r.from, o.Status) {
		return fmt.Errorf("%w: the request is %s", task.ErrState, o.Status)
	}
	switch r.by {
	case byFlow:
		if flow == nil {
			return task.ErrForbidden
		}
		if err := flow.handling(c); err != nil {
			return err
		}
		if _, err := s.enabled(flow.node, a.Key); err != nil {
			return err
		}
		if a.Handler == HandlerApprove {
			if n, ok := s.reviewedAgain(flow.def, flow.node, o.PluginKey); ok {
				return &blocked{msg: fmt.Sprintf("流程配置有误：「%s」后会立即执行，不会再经过「%s」。需要 Admin 修改后重新发布", a.Label, n.Name)}
			}
		}
		return s.canReview(ctx, a, o, c.User)
	case byOwnerOrOrigin:
		if o.OwnerId == c.User {
			return nil
		}
	}
	if origin == nil {
		return task.ErrForbidden
	}
	if err := origin.handling(c); err != nil {
		return err
	}
	// 原任务停在发起申请的节点上即可：重提、撤回跟着「申请」一起出现，不需要 Admin 单独启用。
	// 同一任务里审批时，任务在审批节点上的处理人（COE）因此不能替申请人重提或撤回。
	if !s.handles(origin.node, o.PluginKey, HandlerSubmit) {
		return fmt.Errorf("%w: the task is not at the node that submits %s", task.ErrState, o.PluginKey)
	}
	return nil
}

// handles 报告节点上这个插件的配置完整，且启用了某种处理器的动作（如发起申请、通过）。
func (s *Service) handles(n tasktype.Node, key, handler string) bool {
	np, ok := pluginOn(n, key)
	e := s.plugins[key]
	if !ok || e == nil || !s.usable(np) {
		return false
	}
	for _, k := range np.Actions {
		if a, ok := e.m.Action(k); ok && a.Handler == handler {
			return true
		}
	}
	return false
}

// reviewsInline 报告审批是否就在发起任务的下一个节点：申请提交后任务进入下一个节点，且那个节点启用了这个插件的「通过」。
// 这时不另建审批任务，单据的审批任务就是发起任务本身（flow_task_id = origin_task_id）。
func (s *Service) reviewsInline(src *source, np tasktype.NodePlugin, a Action) bool {
	if np.On[a.Outcome] != tasktype.MoveNext {
		return false
	}
	next, ok := src.def.Next(src.node.ID)
	return ok && s.handles(next, np.Plugin, HandlerApprove)
}

// inline 报告单据是否在发起它的任务里审批。
func inline(o *model.PluginObject) bool { return o.OriginTaskId != 0 && o.FlowTaskId == o.OriginTaskId }

// sources 取单据的审批任务与发起任务；单据已结束时不需要（没有可做的动作）。
func (s *Service) sources(ctx context.Context, o *model.PluginObject) (flow, origin *source, err error) {
	if !Phase(o.Phase).Open() {
		return nil, nil, nil
	}
	if o.FlowTaskId > 0 {
		if flow, err = s.source(ctx, Origin{TaskID: int64(o.FlowTaskId)}); err != nil {
			return nil, nil, err
		}
	}
	if o.OriginTaskId > 0 {
		if origin, err = s.source(ctx, Origin{TaskID: int64(o.OriginTaskId)}); err != nil {
			return nil, nil, err
		}
	}
	return flow, origin, nil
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
	var create *task.CreateCmd // 审批在别的任务类型里：另建审批任务
	if !s.reviewsInline(src, np, a) {
		if create, err = s.flowTask(ctx, e, Request{ID: id, OwnerID: c.User, Form: form, Now: s.Now()}, id); err != nil {
			return 0, err
		}
	}
	move, err := s.move(ctx, src, np, a)
	if err != nil {
		return 0, err
	}
	move.Actor, move.Object, move.ExpectNode = c.User, id, src.task.NodeID

	obj := &model.PluginObject{PluginKey: e.m.Key, PluginVersion: e.m.Version, ObjectType: e.m.Object.Type, ObjectId: id, OwnerId: c.User,
		Phase: int64(PhaseInProgress), Status: StatusPendingReview, Revision: 1, Version: 1, OriginTaskId: uint64(src.task.ID),
		Data: encode(Data{Form: form, Locked: locked, Submitter: c.User, RepeatKeys: repeatKeys(e, form, s.Now())})}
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
		obj.FlowTaskId = uint64(src.task.ID) // 同一任务里审批
		if create != nil {
			t, ids, err := s.Tasks.CreateTx(ctx, session, *create)
			if err != nil {
				return err
			}
			*kick = append(*kick, ids...)
			obj.FlowTaskId = uint64(t.ID)
		}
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

// decide 执行审批流程上的动作：通过、驳回（审批任务上），重提、撤回（发起申请的原任务上）。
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
	flow, origin, err := s.sources(ctx, seen)
	if err != nil {
		return 0, err
	}
	if err := s.allowed(ctx, r, a, seen, flow, origin, c); err != nil {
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
	req := Request{ID: seen.ObjectId, OwnerID: seen.OwnerId, Form: form, Now: s.Now()}

	// 事务外先算好要写的任务事件：审批任务怎么走、原任务怎么走、是否要新的审批任务。
	var flowEv, originEv *task.Event
	var create *task.CreateCmd
	logTask := int64(seen.FlowTaskId)
	same := inline(seen) // 审批就在发起任务里：只有一个任务要动
	switch {
	case r.by == byFlow:
		np, _ := flow.node.PluginAction(a.Key)
		ev, err := s.move(ctx, flow, np, a)
		if err != nil {
			return 0, err
		}
		ev.Actor, ev.Note, ev.Object, ev.ExpectNode = c.User, note, seen.ObjectId, flow.task.NodeID
		if changed && !same { // 同一任务里审批时，任务字段是信号本身的数据，不能用申请内容覆盖
			ev.Fields, _ = json.Marshal(e.Requester.TaskFields(req))
		}
		flowEv = &ev
		if a.Handler == HandlerReject && !same && origin != nil && !origin.task.Status.IsTerminal() {
			// 驳回回到发起申请的原任务：在原任务历史里留下原因，由原任务的处理人修改重提。
			originEv = &task.Event{Kind: task.EvPlugin, Action: a.Key, Label: e.m.Object.Name + "被驳回", Actor: c.User, System: true,
				Move: tasktype.MoveStay, Note: note, Object: seen.ObjectId}
		}
	case a.Handler == HandlerResubmit:
		np, _ := pluginOn(origin.node, e.m.Key)
		ev, err := s.move(ctx, origin, np, a)
		if err != nil {
			return 0, err
		}
		ev.Actor, ev.Note, ev.Object, ev.ExpectNode = c.User, note, seen.ObjectId, origin.task.NodeID
		originEv = &ev
		// 另建审批任务的流程：重提生成新的审批任务；单号不变，任务 key 带上版本，和旧审批任务区分开。
		// 同一任务里审批：按发起节点的 on（submitted: next）回到审批节点即可。
		if !same {
			if create, err = s.flowTask(ctx, e, req, fmt.Sprintf("%s:%d", seen.ObjectId, seen.Version)); err != nil {
				return 0, err
			}
		}
		logTask = origin.task.ID
	case a.Handler == HandlerWithdraw:
		switch {
		case same && flow != nil && !flow.task.Status.IsTerminal() && s.handles(flow.node, e.m.Key, HandlerApprove):
			// 同一任务里审批、任务还在审批节点：退回发起节点，交给上次处理的人
			ev, err := s.moveTo(ctx, flow, tasktype.MoveBack)
			if err != nil {
				return 0, err
			}
			ev.Action, ev.Label, ev.Actor, ev.System, ev.Note, ev.Object, ev.ExpectNode = a.Key, a.Label, c.User, true, note, seen.ObjectId, flow.task.NodeID
			flowEv = &ev
		case !same && flow != nil && !flow.task.Status.IsTerminal(): // 驳回后审批任务已经完结，只有审批中才要关闭它
			flowEv = &task.Event{Kind: task.EvPlugin, Action: a.Key, Label: a.Label, Actor: c.User, System: true,
				Move: tasktype.MoveClose, Note: note, Object: seen.ObjectId, ExpectNode: flow.task.NodeID}
		}
		if origin != nil && origin.task.AssigneeID == c.User {
			logTask = origin.task.ID
		}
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
		if flowEv != nil {
			_, ids, err := s.Tasks.DoTx(ctx, session, int64(o.FlowTaskId), *flowEv)
			if err != nil {
				return err
			}
			*kick = append(*kick, ids...)
		}
		if create != nil {
			t, ids, err := s.Tasks.CreateTx(ctx, session, *create)
			if err != nil {
				return err
			}
			*kick = append(*kick, ids...)
			o.FlowTaskId = uint64(t.ID)
		}
		if originEv != nil {
			_, ids, err := s.Tasks.DoTx(ctx, session, int64(o.OriginTaskId), *originEv)
			if err != nil {
				return err
			}
			*kick = append(*kick, ids...)
		}
		o.Status, o.Phase, o.LastError, o.SyncAttempts = r.to, int64(phase), "", 0
		o.Version++
		if changed {
			o.Revision++
			if err := s.addRevision(ctx, session, o, form, c.User, a.Label); err != nil {
				return err
			}
		}
		data.Form, data.Note = form, note
		if a.Handler == HandlerResubmit {
			data.Submitter = c.User
		}
		if r.form {
			data.RepeatKeys = repeatKeys(e, form, s.Now())
		}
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
		if err := s.log(ctx, session, o, in.IdemKey, a.Key, c.User, logTask, in.hash(), result, msg); err != nil {
			return err
		}
		switch a.Handler {
		case HandlerApprove:
			title := fmt.Sprintf("%s已通过", e.m.Object.Name)
			if changed {
				title += "，审批人修改了内容"
			}
			return s.notifyOwner(ctx, session, e, o, title, kick)
		case HandlerReject:
			title := fmt.Sprintf("%s被驳回，请在原任务里修改后重提", e.m.Object.Name)
			if err := s.notifyOwner(ctx, session, e, o, title, kick); err != nil {
				return err
			}
			if !same && origin != nil && origin.task.AssigneeID != "" && origin.task.AssigneeID != o.OwnerId { // 原任务已转交给别人
				return s.notifyUser(ctx, session, e, o, origin.task.AssigneeID, title, kick)
			}
		case HandlerWithdraw:
			return s.originFinish(ctx, session, e, o, PhaseCanceled, kick)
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
	m := tasktype.MoveStay
	if v := np.On[a.Outcome]; a.Outcome != "" && v != "" {
		m = v
	}
	ev, err := s.moveTo(ctx, src, m)
	ev.Action, ev.Label = a.Key, a.Label
	return ev, err
}

// moveTo 求任务按走向 m 离开当前节点时的处理人。
func (s *Service) moveTo(ctx context.Context, src *source, m string) (task.Event, error) {
	ev := task.Event{Kind: task.EvPlugin, Move: m}
	to, ok := src.def.Next(src.node.ID)
	if m == tasktype.MoveBack {
		to, ok = src.def.Prev(src.node.ID)
	}
	resolve := func() (assign.Target, error) {
		return s.Assign.Resolve(ctx, to, assign.WithKey(tasktype.DecodeValues(src.task.Fields), src.task.BizKey))
	}
	var err error
	switch {
	case ok && m == tasktype.MoveNext:
		ev.Target, err = resolve()
	case ok && m == tasktype.MoveBack: // 与内置「退回」相同：回到该节点上次的处理人
		ev.Target, err = s.Tasks.BackTarget(ctx, src.task, to, resolve)
	}
	return ev, err
}

// pluginOn 返回节点上某个插件的配置。
func pluginOn(n tasktype.Node, key string) (tasktype.NodePlugin, bool) {
	for _, np := range n.Plugins {
		if np.Plugin == key {
			return np, true
		}
	}
	return tasktype.NodePlugin{}, false
}

// originFinish 在单据结束时按发起节点的 on 推动原任务，如 succeeded: close。原任务已离开该节点或已完结时不动。
// 在写回单据的同一个事务里调用。
func (s *Service) originFinish(ctx context.Context, session sqlx.Session, e *entry, o *model.PluginObject, p Phase, kick *[]uint64) error {
	outcome := p.Outcome()
	if o.OriginTaskId == 0 || outcome == "" {
		return nil
	}
	src, err := s.source(ctx, Origin{TaskID: int64(o.OriginTaskId)})
	if err != nil || src.task.Status.IsTerminal() {
		return err
	}
	np, ok := pluginOn(src.node, e.m.Key)
	if !ok || !s.usable(np) {
		return nil
	}
	m := np.On[outcome]
	if m == "" || m == tasktype.MoveStay {
		return nil
	}
	ev, err := s.moveTo(ctx, src, m)
	if err != nil {
		return err
	}
	ev.Action, ev.Label = e.m.Key+"."+outcome, e.m.Object.Name+e.m.Object.Statuses[o.Status].Label
	ev.System, ev.Object, ev.ExpectNode = true, o.ObjectId, src.task.NodeID
	_, ids, err := s.Tasks.DoTx(ctx, session, src.task.ID, ev)
	if errors.Is(err, task.ErrStale) || errors.Is(err, task.ErrState) { // 读到之后任务刚好被人推走了
		return nil
	}
	if err != nil {
		return err
	}
	*kick = append(*kick, ids...)
	return nil
}

// blocked 是「还有未结束的单据，不能完结任务」。
type blocked struct{ msg string }

func (b *blocked) Error() string { return b.msg }
func (b *blocked) Unwrap() error { return task.ErrState }

// ends 报告事件是否会完结任务。
func ends(ev task.Event) bool {
	if ev.Kind == task.EvAct {
		return ev.Action == tasktype.ActionClose || ev.Action == tasktype.ActionNoResponse
	}
	return ev.Kind == task.EvPlugin && ev.Move == tasktype.MoveClose
}

// denied 是「这个人不能做」，原因直接显示给用户。
type denied struct{ msg string }

func (d *denied) Error() string { return d.msg }
func (d *denied) Unwrap() error { return task.ErrForbidden }

// Guard 是任务事件的前置检查，由 task.Store 在锁住任务行之后调用。
func (s *Service) Guard(ctx context.Context, session sqlx.Session, t *task.Task, ev task.Event) error {
	switch {
	case ev.Kind == task.EvClaim:
		return s.guardReviewer(ctx, session, t, ev.Actor)
	case ev.Kind == task.EvTransfer && ev.Assignee != "":
		return s.guardReviewer(ctx, session, t, ev.Assignee)
	}
	return s.guardClose(ctx, session, t, ev)
}

// guardReviewer 阻止不能审批的人认领或接手审批中的任务，否则任务会停在一个什么都做不了的人手里。
func (s *Service) guardReviewer(ctx context.Context, session sqlx.Session, t *task.Task, user string) error {
	o, err := s.objects.WithSession(session).OpenByFlow(ctx, uint64(t.ID))
	if errors.Is(err, model.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	e := s.plugins[o.PluginKey]
	if e == nil || !slices.Contains(rules[HandlerApprove].from, o.Status) {
		return nil
	}
	def, err := s.Types.Load(ctx, t.TaskType, t.TypeVersion)
	if err != nil {
		return err
	}
	n, _, ok := def.Node(t.NodeID)
	if !ok || !s.handles(n, o.PluginKey, HandlerApprove) { // 同一任务里审批，但任务不在审批节点上
		return nil
	}
	a, _ := e.m.byHandler(HandlerApprove)
	return s.canReview(ctx, a, o, user)
}

// canReview 校验 user 能不能审批这张单据：不能审批自己申请或提交的，且要有动作声明的权限。
func (s *Service) canReview(ctx context.Context, a Action, o *model.PluginObject, user string) error {
	data, err := decodeData(o)
	if err != nil {
		return err
	}
	if user == o.OwnerId || user == data.Submitter {
		return &denied{msg: "不能审批自己提交的申请，请交给其他审批人"}
	}
	if a.Permission == "" {
		return nil
	}
	ok := false
	if s.Authz != nil {
		if ok, err = s.Authz.Allowed(ctx, user, a.Permission); err != nil {
			return err
		}
	}
	if !ok {
		return &denied{msg: fmt.Sprintf("%s 没有审批权限（%s）", user, a.Permission)}
	}
	return nil
}

// guardClose 阻止在还有未结束（进行中或已驳回）的单据时完结发起它的任务。
// 检查时任务行已锁住，与提交申请互斥（提交也先锁原任务）。单据自己推动的完结（如发放成功后 succeeded: close）不受限制。
func (s *Service) guardClose(ctx context.Context, session sqlx.Session, t *task.Task, ev task.Event) error {
	if !ends(ev) {
		return nil
	}
	o, err := s.objects.WithSession(session).OpenByOrigin(ctx, uint64(t.ID))
	if errors.Is(err, model.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if ev.Object == o.ObjectId {
		return nil
	}
	return &blocked{msg: s.blockedMsg(o)}
}

// Blocking 返回任务不能完结的原因；可以完结时为空。用于在按钮上提示。
func (s *Service) Blocking(ctx context.Context, taskID int64) (string, error) {
	o, err := s.objects.OpenByOrigin(ctx, uint64(taskID))
	if errors.Is(err, model.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return s.blockedMsg(o), nil
}

func (s *Service) blockedMsg(o *model.PluginObject) string {
	name, label := "单据", o.Status
	if m := s.Manifest(o.PluginKey); m != nil && m.Object != nil {
		name, label = m.Object.Name, m.Object.Statuses[o.Status].Label
	}
	return fmt.Sprintf("%s %s %s，结束后才能完结任务", name, o.ObjectId, label)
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
	return s.notifyUser(ctx, session, e, o, o.OwnerId, title, kick)
}

// notifyUser 把单据进展私聊给某个人。
func (s *Service) notifyUser(ctx context.Context, session sqlx.Session, e *entry, o *model.PluginObject, user, title string, kick *[]uint64) error {
	card := tasktype.RenderedCard{Title: title, NodeName: e.m.Name, TaskURL: s.ObjectURL(e.m.Key, o.ObjectId),
		Fields: []tasktype.KV{{Label: "单号", Value: o.ObjectId}, {Label: "状态", Value: e.m.Object.Statuses[o.Status].Label}}}
	if o.Status == StatusRejected && o.OriginTaskId > 0 && s.Tasks.TaskURL != nil { // 驳回后去原任务里修改
		card.TaskURL = s.Tasks.TaskURL(int64(o.OriginTaskId))
	}
	ob := s.outbox.WithSession(session)
	key := fmt.Sprintf("plugin:%d:%d:%s", o.Id, o.Version, user)
	if err := ob.Add(ctx, &model.Outbox{TaskId: o.FlowTaskId, Kind: notify.KindUser, Target: user, Payload: encode(card), IdemKey: key, NextAt: s.Now()}); err != nil {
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
