package model

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zeromicro/go-zero/core/stores/sqlx"
)

var _ PluginObjectModel = (*customPluginObjectModel)(nil)

type (
	// PluginObjectModel is an interface to be customized, add more methods here,
	// and implement the added methods in customPluginObjectModel.
	PluginObjectModel interface {
		pluginObjectModel
		WithSession(session sqlx.Session) PluginObjectModel
		// FindOneForUpdate 在事务内锁住单据行。
		FindOneForUpdate(ctx context.Context, id uint64) (*PluginObject, error)
		// LatestByTask 返回任务关联（发起或审批）的最新单据。
		LatestByTask(ctx context.Context, pluginKey string, taskID uint64) (*PluginObject, error)
		// OpenByOrigin 返回从这个任务发起、还没有结束（进行中或已驳回）的最新单据，不分插件。
		OpenByOrigin(ctx context.Context, taskID uint64) (*PluginObject, error)
		// OpenByFlow 返回审批任务是这个任务、还没有结束的单据，不分插件。
		OpenByFlow(ctx context.Context, taskID uint64) (*PluginObject, error)
		// Similar 返回同一插件里与 o 有相同重复依据（data.repeat_keys）、进行中或已执行、since 之后有过变化的其他单据，新的在前。
		Similar(ctx context.Context, o *PluginObject, keys []string, since time.Time, limit int) ([]*PluginObject, error)
		// List 返回单据列表，新的在前。
		List(ctx context.Context, f PluginObjectFilter) ([]*PluginObject, error)
		// DueSync 返回到期待处理的单据 id。
		DueSync(ctx context.Context, now time.Time, limit int) ([]uint64, error)
		// ClaimSync 把到期单据的处理时间推到 until，返回是否抢到（多实例只有一个处理）。
		ClaimSync(ctx context.Context, id uint64, now, until time.Time) (bool, error)
		// PullSync 把晚于 after 的下次处理提前到 now，返回是否改动。没有安排（NULL）或不晚于 after 时不改：
		// 正在处理的单据的 next_sync_at 是抢占的租期（不晚于 now + 租期），不能提前，否则会被两个实例同时处理。
		PullSync(ctx context.Context, id uint64, now, after time.Time) (bool, error)
	}

	// PluginObjectFilter 是单据列表的条件。Owner、Reviewer、TaskID 三选一。
	PluginObjectFilter struct {
		Owner     string // 我提交的
		Reviewer  string // 我处理过、但不是我提交的
		TaskID    uint64 // 某个任务发起或审批的
		PluginKey string
		Before    uint64 // 上一页最后一行的 id，0 = 第一页
		Limit     int
	}

	customPluginObjectModel struct {
		*defaultPluginObjectModel
	}
)

// NewPluginObjectModel returns a model for the database table.
func NewPluginObjectModel(conn sqlx.SqlConn) PluginObjectModel {
	return &customPluginObjectModel{
		defaultPluginObjectModel: newPluginObjectModel(conn),
	}
}

func (m *customPluginObjectModel) WithSession(session sqlx.Session) PluginObjectModel {
	return NewPluginObjectModel(sqlx.NewSqlConnFromSession(session))
}

func (m *customPluginObjectModel) one(ctx context.Context, q string, args ...any) (*PluginObject, error) {
	var out PluginObject
	err := m.conn.QueryRowCtx(ctx, &out, q, args...)
	if err == sqlx.ErrNotFound {
		return nil, ErrNotFound
	}
	return &out, err
}

func (m *customPluginObjectModel) FindOneForUpdate(ctx context.Context, id uint64) (*PluginObject, error) {
	return m.one(ctx, fmt.Sprintf("select %s from %s where `id` = ? for update", pluginObjectRows, m.table), id)
}

// byTask 用调用记录兜住「业务方拒绝后换了审批任务」的情况：旧审批任务仍能找到单据。
const byTask = "(`origin_task_id` = ? or `flow_task_id` = ? or `id` in (select `object_pk` from `plugin_invocation` where `task_id` = ?))"

func (m *customPluginObjectModel) LatestByTask(ctx context.Context, pluginKey string, taskID uint64) (*PluginObject, error) {
	return m.one(ctx, fmt.Sprintf("select %s from %s where `plugin_key` = ? and %s order by `id` desc limit 1", pluginObjectRows, m.table, byTask),
		pluginKey, taskID, taskID, taskID)
}

func (m *customPluginObjectModel) OpenByOrigin(ctx context.Context, taskID uint64) (*PluginObject, error) {
	return m.one(ctx, fmt.Sprintf("select %s from %s where `origin_task_id` = ? and `phase` in (1, 2) order by `id` desc limit 1", pluginObjectRows, m.table), taskID)
}

func (m *customPluginObjectModel) OpenByFlow(ctx context.Context, taskID uint64) (*PluginObject, error) {
	return m.one(ctx, fmt.Sprintf("select %s from %s where `flow_task_id` = ? and `phase` in (1, 2) order by `id` desc limit 1", pluginObjectRows, m.table), taskID)
}

func (m *customPluginObjectModel) Similar(ctx context.Context, o *PluginObject, keys []string, since time.Time, limit int) ([]*PluginObject, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	args := []any{o.PluginKey, o.ObjectType, o.Id, since}
	for _, k := range keys {
		args = append(args, k)
	}
	match := strings.TrimSuffix(strings.Repeat("json_contains(`data`, json_quote(?), '$.repeat_keys') or ", len(keys)), " or ")
	var out []*PluginObject
	q := fmt.Sprintf("select %s from %s where `plugin_key` = ? and `object_type` = ? and `id` <> ? and `updated_at` >= ? and `phase` in (1, 3, 4) and (%s) order by `id` desc limit ?",
		pluginObjectRows, m.table, match)
	return out, m.conn.QueryRowsCtx(ctx, &out, q, append(args, limit)...)
}

func (m *customPluginObjectModel) List(ctx context.Context, f PluginObjectFilter) ([]*PluginObject, error) {
	var where []string
	var args []any
	switch {
	case f.Owner != "":
		where, args = append(where, "`owner_id` = ?"), append(args, f.Owner)
	case f.Reviewer != "":
		where = append(where, "`id` in (select `object_pk` from `plugin_invocation` where `actor_id` = ?)", "`owner_id` <> ?")
		args = append(args, f.Reviewer, f.Reviewer)
	case f.TaskID > 0:
		where, args = append(where, byTask), append(args, f.TaskID, f.TaskID, f.TaskID)
	default:
		return nil, nil
	}
	if f.PluginKey != "" {
		where, args = append(where, "`plugin_key` = ?"), append(args, f.PluginKey)
	}
	if f.Before > 0 {
		where, args = append(where, "`id` < ?"), append(args, f.Before)
	}
	var out []*PluginObject
	q := fmt.Sprintf("select %s from %s where %s order by `id` desc limit ?", pluginObjectRows, m.table, strings.Join(where, " and "))
	return out, m.conn.QueryRowsCtx(ctx, &out, q, append(args, f.Limit)...)
}

func (m *customPluginObjectModel) DueSync(ctx context.Context, now time.Time, limit int) ([]uint64, error) {
	var out []uint64
	q := fmt.Sprintf("select `id` from %s where `next_sync_at` <= ? order by `next_sync_at` limit ?", m.table)
	return out, m.conn.QueryRowsCtx(ctx, &out, q, now, limit)
}

func (m *customPluginObjectModel) ClaimSync(ctx context.Context, id uint64, now, until time.Time) (bool, error) {
	res, err := m.conn.ExecCtx(ctx, fmt.Sprintf("update %s set `next_sync_at` = ? where `id` = ? and `next_sync_at` <= ?", m.table), until, id, now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (m *customPluginObjectModel) PullSync(ctx context.Context, id uint64, now, after time.Time) (bool, error) {
	res, err := m.conn.ExecCtx(ctx, fmt.Sprintf("update %s set `next_sync_at` = ? where `id` = ? and `next_sync_at` > ?", m.table), now, id, after)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
