package task

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zeromicro/go-zero/core/stores/sqlx"

	"github.com/alex2025-sh/ai-workbench/internal/assign"
	"github.com/alex2025-sh/ai-workbench/internal/model"
	"github.com/alex2025-sh/ai-workbench/internal/notify"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
)

// ErrNotFound 表示任务不存在。
var ErrNotFound = errors.New("task: not found")

// Defs 加载任务固定的任务类型版本。
type Defs interface {
	Load(ctx context.Context, key string, version int) (*tasktype.TaskType, error)
}

// Store 是任务中心：一次事件 = 一个短事务（锁任务行 → Apply → 写任务、历史、经手人、outbox），提交后投递通知。
type Store struct {
	conn    sqlx.SqlConn
	tasks   model.TaskModel
	events  model.TaskEventModel
	parts   model.TaskParticipantModel
	outbox  model.OutboxModel
	Defs    Defs
	Notify  *notify.Dispatcher
	Now     func() time.Time
	TaskURL func(id int64) string // 工作台任务详情的地址，写进 Lark 卡片的按钮
}

// NewStore 创建 Store。
func NewStore(conn sqlx.SqlConn, defs Defs, d *notify.Dispatcher, now func() time.Time) *Store {
	return &Store{conn: conn, tasks: model.NewTaskModel(conn), events: model.NewTaskEventModel(conn),
		parts: model.NewTaskParticipantModel(conn), outbox: model.NewOutboxModel(conn), Defs: defs, Notify: d, Now: now,
		TaskURL: func(id int64) string { return fmt.Sprintf("/tasks/%d", id) }}
}

// Get 返回任务。
func (s *Store) Get(ctx context.Context, id int64) (*Task, error) {
	row, err := s.tasks.FindOne(ctx, uint64(id))
	if errors.Is(err, model.ErrNotFound) {
		return nil, fmt.Errorf("%w: %d", ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	t := fromRow(row)
	return &t, nil
}

// CreateCmd 创建任务。
type CreateCmd struct {
	TaskType string
	Version  int
	Key      string
	Fields   json.RawMessage
	SourceAt int64
	Target   assign.Target // 第一个节点的处理人，调用方在事务外求好
	Actor    string        // 从另一个任务发起时的操作人；数据源创建时为空
	Ext      Ext
}

// Create 创建任务。同一任务类型同一 key 已有跟踪中的任务时返回 created=false。
func (s *Store) Create(ctx context.Context, cmd CreateCmd) (*Task, bool, error) {
	var t *Task
	err := s.transact(ctx, func(x *tx) (err error) {
		t, err = x.create(ctx, cmd)
		return err
	})
	if isDuplicate(err) {
		return nil, false, nil
	}
	return t, err == nil, err
}

// Do 对任务应用一次事件：锁任务行 → Apply → 写回，提交后投递通知。
func (s *Store) Do(ctx context.Context, id int64, ev Event) (*Task, error) {
	var t *Task
	err := s.transact(ctx, func(x *tx) (err error) {
		t, err = x.do(ctx, id, ev)
		return err
	})
	return t, err
}

// ErrLinkedOpen 表示这个任务已经有进行中的同类关联任务。
var ErrLinkedOpen = fmt.Errorf("%w: 已有进行中的申请，请先处理完", ErrState)

// CreateLinked 从任务 id 发起一个关联任务 cmd，两边的 ext.links 互相记录。submit 非空时，创建后立即提交，
// 新任务直接到审批节点。全部在一个事务里：要么两个任务都写好，要么什么都没发生。
//
// 同一个任务、同一任务类型只允许有一个进行中的关联任务。来源任务的行锁保证连点和并发提交只成功一次。
func (s *Store) CreateLinked(ctx context.Context, id int64, ev Event, cmd CreateCmd, submit *Event) (*Task, error) {
	var out *Task
	err := s.transact(ctx, func(x *tx) error {
		row, err := s.tasks.WithSession(x.session).FindOneForUpdate(ctx, uint64(id))
		if errors.Is(err, model.ErrNotFound) {
			return fmt.Errorf("%w: %d", ErrNotFound, id)
		}
		if err != nil {
			return err
		}
		origin := fromRow(row)
		linked, err := s.linked(ctx, s.tasks.WithSession(x.session), origin.Ext.LinksOf(RelCreated))
		if err != nil {
			return err
		}
		if openOf(linked, cmd.TaskType) != nil {
			return ErrLinkedOpen
		}
		cmd.Key = fmt.Sprintf("T%d-%d", id, len(linked)+1)
		cmd.Ext.Links = []Link{{TaskID: id, Rel: RelOrigin}}
		if out, err = x.create(ctx, cmd); err != nil {
			return err
		}
		ev.Created = out.ID
		if _, err = x.do(ctx, id, ev); err != nil || submit == nil {
			return err
		}
		out, err = x.do(ctx, out.ID, *submit)
		return err
	})
	return out, err
}

// Linked 返回任务的关联任务，顺序与 ext.links 一致。
func (s *Store) Linked(ctx context.Context, t *Task) ([]Task, error) {
	ids := make([]int64, 0, len(t.Ext.Links))
	for _, l := range t.Ext.Links {
		ids = append(ids, l.TaskID)
	}
	return s.linked(ctx, s.tasks, ids)
}

// OpenLinked 返回从 t 发起的、还没结束的某类任务；没有时为 nil。
func (s *Store) OpenLinked(ctx context.Context, t *Task, taskType string) (*Task, error) {
	list, err := s.linked(ctx, s.tasks, t.Ext.LinksOf(RelCreated))
	return openOf(list, taskType), err
}

func (s *Store) linked(ctx context.Context, m model.TaskModel, ids []int64) ([]Task, error) {
	out := make([]Task, 0, len(ids))
	for _, id := range ids {
		row, err := m.FindOne(ctx, uint64(id))
		if err != nil {
			return nil, err
		}
		out = append(out, fromRow(row))
	}
	return out, nil
}

func openOf(list []Task, taskType string) *Task {
	for i := range list {
		if list[i].TaskType == taskType && !list[i].Status.IsTerminal() {
			return &list[i]
		}
	}
	return nil
}

// tx 是一个事务里的写操作，记下提交后要投递的 outbox id。
type tx struct {
	s       *Store
	session sqlx.Session
	kick    []uint64
}

func (s *Store) transact(ctx context.Context, fn func(*tx) error) error {
	var kick []uint64
	err := s.conn.TransactCtx(ctx, func(ctx context.Context, session sqlx.Session) error {
		x := &tx{s: s, session: session}
		if err := fn(x); err != nil {
			return err
		}
		kick = x.kick
		return nil
	})
	if err != nil {
		return err
	}
	s.Notify.Kick(kick)
	return nil
}

func (x *tx) create(ctx context.Context, cmd CreateCmd) (*Task, error) {
	s := x.s
	def, err := s.Defs.Load(ctx, cmd.TaskType, cmd.Version)
	if err != nil {
		return nil, err
	}
	res, err := Apply(def, &Task{TaskType: cmd.TaskType, TypeVersion: cmd.Version, BizKey: cmd.Key, Fields: cmd.Fields, SourceAt: cmd.SourceAt, Ext: cmd.Ext},
		Event{Kind: EvCreate, Actor: cmd.Actor, Now: s.Now(), Target: cmd.Target})
	if err != nil {
		return nil, err
	}
	t := res.Task
	r, err := s.tasks.WithSession(x.session).Insert(ctx, toRow(t))
	if err != nil {
		return nil, err
	}
	if t.ID, err = r.LastInsertId(); err != nil {
		return nil, err
	}
	kick, err := s.record(ctx, x.session, def, nil, t, EvCreate, cmd.Actor, res)
	x.kick = append(x.kick, kick...)
	return &t, err
}

func (x *tx) do(ctx context.Context, id int64, ev Event) (*Task, error) {
	s := x.s
	if ev.Now.IsZero() {
		ev.Now = s.Now()
	}
	row, err := s.tasks.WithSession(x.session).FindOneForUpdate(ctx, uint64(id))
	if errors.Is(err, model.ErrNotFound) {
		return nil, fmt.Errorf("%w: %d", ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	cur := fromRow(row)
	def, err := s.Defs.Load(ctx, cur.TaskType, cur.TypeVersion)
	if err != nil {
		return nil, err
	}
	res, err := Apply(def, &cur, ev)
	if err != nil {
		return nil, err
	}
	next := toRow(res.Task)
	next.Id = row.Id
	if err := s.tasks.WithSession(x.session).Update(ctx, next); err != nil {
		return nil, err
	}
	kick, err := s.record(ctx, x.session, def, &cur, res.Task, ev.Kind, ev.Actor, res)
	x.kick = append(x.kick, kick...)
	return &res.Task, err
}

// record 在事务内写历史、经手人与 outbox，返回需要立即投递的 outbox id。
func (s *Store) record(ctx context.Context, session sqlx.Session, def *tasktype.TaskType, from *Task, to Task, kind EventKind, actor string, res Result) ([]uint64, error) {
	fromStatus := to.Status
	if from != nil {
		fromStatus = from.Status
	}
	if actor == "" {
		actor = "system"
	}
	detail, _ := json.Marshal(res.Detail)
	ev := &model.TaskEvent{TaskId: uint64(to.ID), Kind: string(kind), Actor: actor, NodeId: to.NodeID,
		FromStatus: int64(fromStatus), ToStatus: int64(to.Status), Detail: sql.NullString{String: string(detail), Valid: len(res.Detail) > 0}}
	if kind == EvAct {
		ev.Kind = fmt.Sprint(res.Detail["action"])
	}
	if from != nil && from.NodeID != to.NodeID {
		ev.NodeId = from.NodeID // escalate、submit、approve、reject：记在离开的节点上
	}
	if _, err := s.events.WithSession(session).Insert(ctx, ev); err != nil {
		return nil, err
	}
	parts := s.parts.WithSession(session)
	for _, u := range []string{res.Participant, to.AssigneeID} {
		if u != "" {
			if err := parts.Add(ctx, uint64(to.ID), u); err != nil {
				return nil, err
			}
		}
	}
	ob := s.outbox.WithSession(session)
	var ids []uint64
	add := func(kind, target, payload string) error {
		key := fmt.Sprintf("%d:%d:%s:%s", to.ID, to.Version, kind, target)
		if err := ob.Add(ctx, &model.Outbox{TaskId: uint64(to.ID), Kind: kind, Target: target, Payload: payload, IdemKey: key, NextAt: s.Now()}); err != nil {
			return err
		}
		o, err := ob.FindOneByIdemKey(ctx, key)
		if err == nil {
			ids = append(ids, o.Id)
		}
		return err
	}
	if res.Callout != "" {
		if err := add(notify.KindCallout, res.Callout, "{}"); err != nil {
			return nil, err
		}
	}
	if len(res.Notify) == 0 {
		return ids, nil
	}
	card := def.RenderCard(to.NodeID, to.BizKey, tasktype.DecodeValues(to.Fields), s.TaskURL(to.ID))
	card.Fields = append(card.Fields, res.CardExtra...)
	payload, _ := json.Marshal(card)
	for _, n := range res.Notify {
		kind, target := notify.KindUser, n.User
		if n.Chat != "" {
			kind, target = notify.KindChat, n.Chat
		}
		if err := add(kind, target, string(payload)); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// Tracked 返回某个 key 跟踪中的任务；没有时为 nil。
func (s *Store) Tracked(ctx context.Context, taskType, key string) (*Task, error) {
	row, err := s.tasks.FindOneByTaskTypeTrackKey(ctx, taskType, sql.NullString{String: key, Valid: true})
	if errors.Is(err, model.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t := fromRow(row)
	return &t, nil
}

// ListTracked 返回某个任务类型全部跟踪中的任务。
func (s *Store) ListTracked(ctx context.Context, taskType string) ([]Task, error) {
	rows, err := s.tasks.ListTracked(ctx, taskType)
	if err != nil {
		return nil, err
	}
	out := make([]Task, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromRow(r))
	}
	return out, nil
}

// RefreshFields 刷新业务字段（数据源再次出现时），不改变状态，不重发通知。
func (s *Store) RefreshFields(ctx context.Context, id int64, fields json.RawMessage, sourceAt int64) error {
	return s.tasks.UpdateFields(ctx, uint64(id), string(fields), sourceAt)
}

// WakeDue 把推迟到期的任务回迁待处理，并给到了再次提醒时间的待认领任务再发一次群通知，返回处理条数。
func (s *Store) WakeDue(ctx context.Context, limit int) (int, error) {
	n := 0
	for _, due := range []struct {
		find func(context.Context, time.Time, int) ([]uint64, error)
		kind EventKind
	}{{s.tasks.DueSnoozed, EvWake}, {s.tasks.DueReminders, EvRemind}} {
		ids, err := due.find(ctx, s.Now(), limit)
		if err != nil {
			return n, err
		}
		for _, id := range ids {
			if _, err := s.Do(ctx, int64(id), Event{Kind: due.kind}); err != nil && !errors.Is(err, ErrState) {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

func fromRow(r *model.Task) Task {
	t := Task{
		ID: int64(r.Id), TaskType: r.TaskType, TypeVersion: int(r.TypeVersion), BizKey: r.BizKey, Tracked: r.TrackKey.Valid,
		Fields: json.RawMessage(r.Fields), NodeID: r.NodeId, Status: TaskStatus(r.Status), Priority: TaskPriority(r.Priority),
		AssigneeID: r.AssigneeId, Resolution: Resolution(r.Resolution),
		SourceAt: r.SourceAt, Version: r.Version, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
	if r.Ext.Valid {
		_ = json.Unmarshal([]byte(r.Ext.String), &t.Ext)
	}
	if r.SnoozeUntil.Valid {
		v := r.SnoozeUntil.Time
		t.SnoozeUntil = &v
	}
	if r.ClosedAt.Valid {
		v := r.ClosedAt.Time
		t.ClosedAt = &v
	}
	if r.RemindAt.Valid {
		v := r.RemindAt.Time
		t.RemindAt = &v
	}
	return t
}

func toRow(t Task) *model.Task {
	r := &model.Task{
		Id: uint64(t.ID), TaskType: t.TaskType, TypeVersion: int64(t.TypeVersion), BizKey: t.BizKey, Fields: string(t.Fields),
		NodeId: t.NodeID, Status: int64(t.Status), Priority: int64(t.Priority), AssigneeId: t.AssigneeID,
		Resolution: string(t.Resolution), SourceAt: t.SourceAt, Version: t.Version,
	}
	if len(t.Fields) == 0 {
		r.Fields = "{}"
	}
	if len(t.Ext.Links) > 0 || len(t.Ext.Submitters) > 0 || t.Ext.ByAI || t.Ext.Callout != nil {
		ext, _ := json.Marshal(t.Ext)
		r.Ext = sql.NullString{String: string(ext), Valid: true}
	}
	if t.Tracked {
		r.TrackKey = sql.NullString{String: t.BizKey, Valid: true}
	}
	if t.SnoozeUntil != nil {
		r.SnoozeUntil = sql.NullTime{Time: *t.SnoozeUntil, Valid: true}
	}
	if t.ClosedAt != nil {
		r.ClosedAt = sql.NullTime{Time: *t.ClosedAt, Valid: true}
	}
	if t.RemindAt != nil {
		r.RemindAt = sql.NullTime{Time: *t.RemindAt, Valid: true}
	}
	return r
}

func isDuplicate(err error) bool {
	return err != nil && strings.Contains(err.Error(), "Duplicate entry")
}
