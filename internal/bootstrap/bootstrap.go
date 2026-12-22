// Package bootstrap 组装配置中心、任务中心、数据源、通知与 ticker，供 app/rpc、app/worker、命令行与端到端测试共用。
package bootstrap

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/zeromicro/go-zero/core/logx"
	"slices"
	"strings"
	"time"

	"github.com/zeromicro/go-zero/core/stores/sqlx"

	"github.com/alex2025-sh/ai-workbench/internal/assign"
	"github.com/alex2025-sh/ai-workbench/internal/directory"
	"github.com/alex2025-sh/ai-workbench/internal/model"
	"github.com/alex2025-sh/ai-workbench/internal/notify"
	"github.com/alex2025-sh/ai-workbench/internal/plugin"
	"github.com/alex2025-sh/ai-workbench/internal/registry"
	"github.com/alex2025-sh/ai-workbench/internal/source"
	"github.com/alex2025-sh/ai-workbench/internal/task"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
	"github.com/alex2025-sh/ai-workbench/internal/ticker"
	"github.com/alex2025-sh/ai-workbench/plugins"
)

// Config 是组装所需的配置。
type Config struct {
	DataSource string // 平台库，需要 parseTime=true&loc=UTC
	// Datasources 是 SQL 来源可用的只读连接：名字 → DSN（只读从库账号）。
	Datasources     map[string]string `json:",optional"`
	RelationsFile   string            `json:",optional"` // 本地业务关系表（如 deploy/mock/vip_rm.yaml）
	PermissionsFile string            `json:",optional"` // 本地接口级权限（如 deploy/mock/permissions.yaml）
	WebBase         string            `json:",optional"` // 工作台地址，Lark 卡片的「在工作台处理」按钮指向 WebBase/tasks/:id
	Plugins         plugins.Config    // 各插件的业务方地址
}

// ReadCommitted 在 DSN 上加上 READ-COMMITTED 隔离级别（已指定时不改），避免间隙锁。
func ReadCommitted(dsn string) string {
	if strings.Contains(dsn, "transaction_isolation") || strings.Contains(dsn, "tx_isolation") {
		return dsn
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + "transaction_isolation=%27READ-COMMITTED%27"
}

// Services 是组装后的组件。
type Services struct {
	Conn        sqlx.SqlConn
	Registry    *registry.Registry
	Assign      *assign.Service
	Tasks       *task.Store
	Sources     *source.Runner
	Datasources source.Datasources
	Relations   *assign.StaticRelations
	Authz       directory.Authorizer
	Lark        *notify.Mock
	Notify      *notify.Dispatcher
	Ticker      *ticker.Ticker
	Plugins     *plugin.Service
}

// Build 组装全部组件。now 为 nil 时使用系统时钟；list 缺省为 plugins.All（测试可以换成连到模拟服务的插件）。
func Build(c Config, now func() time.Time, list ...plugin.Plugin) (*Services, error) {
	if now == nil {
		now = time.Now
	}
	sqlx.DisableStmtLog()
	conn := sqlx.NewMysql(ReadCommitted(c.DataSource))
	s := &Services{Conn: conn, Lark: &notify.Mock{}, Datasources: source.Datasources{}}

	for name, dsn := range c.Datasources {
		db, err := sql.Open("mysql", dsn)
		if err != nil {
			return nil, fmt.Errorf("bootstrap: datasource %s: %w", name, err)
		}
		db.SetMaxOpenConns(4)
		s.Datasources[name] = db
	}
	s.Relations = &assign.StaticRelations{}
	if c.RelationsFile != "" {
		r, err := assign.LoadRelations(c.RelationsFile)
		if err != nil {
			return nil, err
		}
		s.Relations = r
	}
	s.Authz = directory.StaticPermissions{}
	if c.PermissionsFile != "" {
		p, err := directory.LoadPermissions(c.PermissionsFile)
		if err != nil {
			return nil, err
		}
		s.Authz = p
	}
	s.Assign = assign.New(s.Relations)
	s.Registry = registry.New(conn, refs{s})
	s.Notify = &notify.Dispatcher{Outbox: model.NewOutboxModel(conn), Sender: s.Lark, Now: now}
	s.Tasks = task.NewStore(conn, s.Registry, s.Notify, now)
	if c.WebBase != "" {
		base := strings.TrimSuffix(c.WebBase, "/")
		s.Tasks.TaskURL = func(id int64) string { return fmt.Sprintf("%s/tasks/%d", base, id) }
	}
	if len(list) == 0 {
		var err error
		if list, err = plugins.All(c.Plugins); err != nil {
			return nil, err
		}
	}
	var err error
	if s.Plugins, err = plugin.New(conn, s.Registry, s.Tasks, s.Assign, now, list...); err != nil {
		return nil, err
	}
	s.Plugins.Authz = s.Authz
	s.Tasks.Guard = s.Plugins.Guard
	if c.WebBase != "" {
		base := strings.TrimSuffix(c.WebBase, "/")
		s.Plugins.ObjectURL = func(k, id string) string { return fmt.Sprintf("%s/requests/%s/%s", base, k, id) }
	}
	s.Sources = &source.Runner{Registry: s.Registry, Datasources: s.Datasources, Tasks: s.Tasks, Assign: s.Assign,
		States: model.NewSourceStateModel(conn), Now: now}
	s.Ticker = &ticker.Ticker{Sources: s.Sources, Tasks: s.Tasks, Notify: s.Notify, Plugins: s.Plugins}
	return s, nil
}

// refs 实现 registry.Refs。
type refs struct{ s *Services }

func (r refs) DatasourceExists(name string) bool { return r.s.Datasources.Exists(name) }
func (r refs) PluginIssues(t *tasktype.TaskType) []tasktype.Issue {
	if r.s.Plugins == nil {
		return nil
	}
	return r.s.Plugins.Issues(t)
}
func (r refs) RelationExists(name string) bool {
	for _, n := range r.s.Relations.Names() {
		if n == name {
			return true
		}
	}
	return false
}

// CheckPlugins 用当前登记的插件清单检查已发布的任务类型：每个任务类型的最新版本，以及还有进行中任务的旧版本。
// 插件随平台升级后，已发布的任务类型不会重新走发布校验，这里尽早把对不上的地方列出来。
//
// 发现问题不阻止启动：运行时每次用到插件都会按任务所在的版本再检查（plugin.Service.enabled），
// 对不上的插件在那个节点上停用（按钮不显示、调用被拒绝），任务本身和其他插件照常工作。
// 返回的 error 只表示检查本身失败（如读库失败）。
func (s *Services) CheckPlugins(ctx context.Context) ([]tasktype.Issue, error) {
	list, err := s.Registry.List(ctx, "", "")
	if err != nil {
		return nil, err
	}
	want := map[string][]int{}
	for _, it := range list {
		if it.LatestVersion > 0 {
			want[it.Key] = append(want[it.Key], it.LatestVersion)
		}
	}
	open, err := s.Tasks.OpenVersions(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range open {
		if !slices.Contains(want[v.TaskType], int(v.TypeVersion)) {
			want[v.TaskType] = append(want[v.TaskType], int(v.TypeVersion))
		}
	}
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var out []tasktype.Issue
	for _, k := range keys {
		versions := want[k]
		slices.Sort(versions)
		for _, v := range versions {
			t, err := s.Registry.Load(ctx, k, v)
			if err != nil {
				return nil, err
			}
			for _, is := range s.Plugins.Issues(t) {
				is.Path = fmt.Sprintf("%s v%d: %s", k, v, is.Path)
				out = append(out, is)
			}
		}
	}
	return out, nil
}

// LogPluginIssues 执行 CheckPlugins 并把问题写成错误日志（rpc 与 worker 启动时调用）。
func (s *Services) LogPluginIssues(ctx context.Context) {
	issues, err := s.CheckPlugins(ctx)
	if err != nil {
		logx.Errorf("bootstrap: check plugins: %v", err)
		return
	}
	for _, is := range issues {
		logx.Errorf("plugin config disabled until republished: %s: %s", is.Path, is.Message)
	}
}
