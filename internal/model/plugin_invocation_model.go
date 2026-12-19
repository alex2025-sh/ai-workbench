package model

import (
	"context"
	"fmt"

	"github.com/zeromicro/go-zero/core/stores/sqlx"
)

var _ PluginInvocationModel = (*customPluginInvocationModel)(nil)

type (
	// PluginInvocationModel is an interface to be customized, add more methods here,
	// and implement the added methods in customPluginInvocationModel.
	PluginInvocationModel interface {
		pluginInvocationModel
		// ListByObject 返回单据的全部调用记录，按发生顺序。
		ListByObject(ctx context.Context, objectPk uint64) ([]*PluginInvocation, error)
		WithSession(session sqlx.Session) PluginInvocationModel
	}

	customPluginInvocationModel struct {
		*defaultPluginInvocationModel
	}
)

// NewPluginInvocationModel returns a model for the database table.
func NewPluginInvocationModel(conn sqlx.SqlConn) PluginInvocationModel {
	return &customPluginInvocationModel{
		defaultPluginInvocationModel: newPluginInvocationModel(conn),
	}
}

func (m *customPluginInvocationModel) WithSession(session sqlx.Session) PluginInvocationModel {
	return NewPluginInvocationModel(sqlx.NewSqlConnFromSession(session))
}

func (m *customPluginInvocationModel) ListByObject(ctx context.Context, objectPk uint64) ([]*PluginInvocation, error) {
	var out []*PluginInvocation
	q := fmt.Sprintf("select %s from %s where `object_pk` = ? order by `id`", pluginInvocationRows, m.table)
	return out, m.conn.QueryRowsCtx(ctx, &out, q, objectPk)
}
