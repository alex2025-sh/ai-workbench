package model

import "github.com/zeromicro/go-zero/core/stores/sqlx"

var _ PluginObjectRevisionModel = (*customPluginObjectRevisionModel)(nil)

type (
	// PluginObjectRevisionModel is an interface to be customized, add more methods here,
	// and implement the added methods in customPluginObjectRevisionModel.
	PluginObjectRevisionModel interface {
		pluginObjectRevisionModel
		WithSession(session sqlx.Session) PluginObjectRevisionModel
	}

	customPluginObjectRevisionModel struct {
		*defaultPluginObjectRevisionModel
	}
)

// NewPluginObjectRevisionModel returns a model for the database table.
func NewPluginObjectRevisionModel(conn sqlx.SqlConn) PluginObjectRevisionModel {
	return &customPluginObjectRevisionModel{
		defaultPluginObjectRevisionModel: newPluginObjectRevisionModel(conn),
	}
}

func (m *customPluginObjectRevisionModel) WithSession(session sqlx.Session) PluginObjectRevisionModel {
	return NewPluginObjectRevisionModel(sqlx.NewSqlConnFromSession(session))
}
