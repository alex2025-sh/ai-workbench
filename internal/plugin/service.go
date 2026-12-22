package plugin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zeromicro/go-zero/core/logx"
	"github.com/zeromicro/go-zero/core/stores/sqlx"

	"github.com/alex2025-sh/ai-workbench/internal/assign"
	"github.com/alex2025-sh/ai-workbench/internal/directory"
	"github.com/alex2025-sh/ai-workbench/internal/model"
	"github.com/alex2025-sh/ai-workbench/internal/task"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
)

// 错误。状态与权限类错误复用 internal/task 的（ErrForbidden、ErrState、ErrStale）。
var (
	ErrNotFound = errors.New("plugin: not found")
	ErrBadInput = errors.New("plugin: bad request")
	ErrUpstream = errors.New("业务系统暂时不可用，请稍后再试")
	// ErrMisconfigured 表示节点上的插件配置与当前清单对不上（插件升级删了动作、参数或结果）。
	ErrMisconfigured = errors.New("插件已升级，这个节点的插件配置需要 Admin 重新发布")
)

// Types 提供已发布的任务类型。
type Types interface {
	Load(ctx context.Context, key string, version int) (*tasktype.TaskType, error)
	Latest(ctx context.Context, key string) (*tasktype.TaskType, int, error)
}

type entry struct {
	Plugin
	m *Manifest
}

// Service 是插件网关。
type Service struct {
	conn        sqlx.SqlConn
	objects     model.PluginObjectModel
	revisions   model.PluginObjectRevisionModel
	invocations model.PluginInvocationModel
	outbox      model.OutboxModel
	plugins     map[string]*entry
	keys        []string // 登记顺序

	Types     Types
	Tasks     *task.Store
	Assign    *assign.Service
	Authz     directory.Authorizer // 校验动作声明的权限；为 nil 时声明了权限的动作一律拒绝
	Now       func() time.Time
	ObjectURL func(pluginKey, id string) string // 单据页地址，写进 Lark 通知

	// Inline 为 true 时 kick 在调用方的 goroutine 里同步执行（测试用）。
	Inline bool
	wg     sync.WaitGroup
}

// New 创建网关并登记插件；清单有问题直接报错。
func New(conn sqlx.SqlConn, types Types, tasks *task.Store, as *assign.Service, now func() time.Time, plugins ...Plugin) (*Service, error) {
	s := &Service{conn: conn, objects: model.NewPluginObjectModel(conn), revisions: model.NewPluginObjectRevisionModel(conn),
		invocations: model.NewPluginInvocationModel(conn), outbox: model.NewOutboxModel(conn), plugins: map[string]*entry{},
		Types: types, Tasks: tasks, Assign: as, Now: now,
		ObjectURL: func(k, id string) string { return "/plugin-objects/" + k + "/" + id }}
	for _, p := range plugins {
		m, err := ParseManifest(p.Manifest)
		if err != nil {
			return nil, err
		}
		if s.plugins[m.Key] != nil {
			return nil, fmt.Errorf("plugin %s registered twice", m.Key)
		}
		if m.Object != nil && p.Requester == nil {
			return nil, fmt.Errorf("plugin %s: object needs a Requester", m.Key)
		}
		if _, ok := m.byHandler(HandlerRead); ok && p.Reader == nil {
			return nil, fmt.Errorf("plugin %s: %s needs a Reader", m.Key, HandlerRead)
		}
		s.plugins[m.Key] = &entry{Plugin: p, m: m}
		s.keys = append(s.keys, m.Key)
	}
	return s, nil
}

// Manifest 返回清单，插件不存在时为 nil。
func (s *Service) Manifest(key string) *Manifest {
	if e := s.plugins[key]; e != nil {
		return e.m
	}
	return nil
}

// Manifests 返回全部清单原文，按登记顺序。
func (s *Service) Manifests() [][]byte {
	out := make([][]byte, 0, len(s.keys))
	for _, k := range s.keys {
		out = append(out, s.plugins[k].Plugin.Manifest)
	}
	return out
}

// action 按动作标识（gift.submit）找到插件与动作。
func (s *Service) action(key string) (*entry, Action, error) {
	pk, _, _ := strings.Cut(key, ".")
	if e := s.plugins[pk]; e != nil {
		if a, ok := e.m.Action(key); ok {
			return e, a, nil
		}
	}
	return nil, Action{}, fmt.Errorf("%w: action %s", ErrNotFound, key)
}

// Caller 是调用人。
type Caller struct {
	User  string
	Admin bool
	Agent bool // 由 AI 代为调用（以 User 的身份）。只能调用 read 动作，commit 动作只能由人在界面上点击
}

// Origin 是动作从哪里发起。
type Origin struct {
	TaskID int64
	NodeID string
}

// Ref 指向一张单据。
type Ref struct{ Type, ID string }

// Data 是单据的内容（plugin_object.data）。
type Data struct {
	Form   Form     `json:"form"`
	Locked []string `json:"locked,omitempty"` // 由任务绑定的只读参数，任何人都不能改
	Note   string   `json:"note,omitempty"`   // 最近一次审批意见
	Result any      `json:"result,omitempty"` // 业务方的执行结果
	// Submitter 是当前内容的提交人（新建或重提）。原任务转交后重提的人可能不是申请人，两者都不能审批。
	Submitter  string   `json:"submitter,omitempty"`
	RepeatKeys []string `json:"repeat_keys,omitempty"` // 判断重复申请的依据，见 Repeater
}

// ObjectView 是返回给调用人的单据。
type ObjectView struct {
	*model.PluginObject
	StatusLabel string
	Allowed     []string
	History     []Event
	Similar     []Similar // 可能重复的其他申请，只在还没建单的单据上给出
}

// Similar 是一张可能重复的申请。
type Similar struct {
	ID, StatusLabel, Owner string
	Matched                []string // 重复的内容，如「Birthday Gift · UID 10000001」
	At                     time.Time
}

// Event 是单据历史中的一条。
type Event struct {
	Action, Label, Actor, Note string
	At                         time.Time
}

// TaskAction 是任务上的一个插件动作按钮。
type TaskAction struct{ Plugin, Action, Label string }

// TaskActions 返回节点上可以作为任务按钮的插件动作，按清单顺序。
func (s *Service) TaskActions(n tasktype.Node) []TaskAction {
	var out []TaskAction
	for _, np := range n.Plugins {
		m := s.Manifest(np.Plugin)
		if m == nil || !s.usable(np) {
			continue
		}
		for _, a := range m.Actions {
			if slices.Contains(np.Actions, a.Key) && slices.Contains(a.Expose, ExposeTask) {
				out = append(out, TaskAction{Plugin: m.Key, Action: a.Key, Label: a.Label})
			}
		}
	}
	return out
}

// AgentActions 返回节点上可以交给 AI 调用的插件动作：只有 read 风险的查询动作（connector:read）。
// 提交、审批这类 commit 动作不在其中，AI 只能帮人准备内容，由人在界面上点击。
func (s *Service) AgentActions(n tasktype.Node) []TaskAction {
	var out []TaskAction
	for _, np := range n.Plugins {
		m := s.Manifest(np.Plugin)
		if m == nil || !s.usable(np) {
			continue
		}
		for _, a := range m.Actions {
			if slices.Contains(np.Actions, a.Key) && a.Risk == RiskRead && a.Handler == HandlerRead {
				out = append(out, TaskAction{Plugin: m.Key, Action: a.Key, Label: a.Label})
			}
		}
	}
	return out
}

// usesUsable 报告节点上是否有这个插件、且配置完整。
func (s *Service) usesUsable(n tasktype.Node, key string) bool {
	for _, np := range n.Plugins {
		if np.Plugin == key && s.usable(np) {
			return true
		}
	}
	return false
}

// Move 是插件动作让任务离开当前节点的一条走向。
type Move struct{ Label, Move string }

// Labels 返回节点上启用的全部插件动作的显示名与走向（流程图用）。
func (s *Service) Labels(n tasktype.Node) ([]string, []Move) {
	var labels []string
	var moves []Move
	for _, np := range n.Plugins {
		if !s.usable(np) {
			continue
		}
		for _, key := range np.Actions {
			_, a, err := s.action(key)
			if err != nil {
				continue
			}
			labels = append(labels, a.Label)
			if m := np.On[a.Outcome]; a.Outcome != "" && m != "" && m != tasktype.MoveStay {
				moves = append(moves, Move{Label: a.Label, Move: m})
			}
			if e := s.plugins[np.Plugin]; a.Handler == HandlerSubmit && e.m.Object != nil { // 单据结束时的走向，如发放成功后完结
				for _, p := range []Phase{PhaseSucceeded, PhasePartial, PhaseFailed, PhaseCanceled} {
					if m := np.On[p.Outcome()]; m != "" && m != tasktype.MoveStay {
						moves = append(moves, Move{Label: e.m.Object.Name + phaseLabels[p], Move: m})
					}
				}
			}
		}
	}
	return labels, moves
}

var phaseLabels = map[Phase]string{PhaseSucceeded: "成功", PhasePartial: "部分失败", PhaseFailed: "失败", PhaseCanceled: "撤回"}

// source 是发起动作的任务与它所在的节点。
type source struct {
	task *task.Task
	def  *tasktype.TaskType
	node tasktype.Node
}

func (s *Service) source(ctx context.Context, o Origin) (*source, error) {
	t, err := s.Tasks.Get(ctx, o.TaskID)
	if err != nil {
		return nil, err
	}
	def, err := s.Types.Load(ctx, t.TaskType, t.TypeVersion)
	if err != nil {
		return nil, err
	}
	if o.NodeID != "" && o.NodeID != t.NodeID {
		return nil, task.ErrStale
	}
	n, _, ok := def.Node(t.NodeID)
	if !ok {
		return nil, fmt.Errorf("plugin: node %s not in %s", t.NodeID, def.Key)
	}
	return &source{task: t, def: def, node: n}, nil
}

// handling 要求调用人正在处理这个任务。
func (src *source) handling(c Caller) error {
	if src.task.Status.IsTerminal() {
		return fmt.Errorf("%w: task is closed", task.ErrState)
	}
	if src.task.AssigneeID == "" || src.task.AssigneeID != c.User {
		return task.ErrForbidden
	}
	return nil
}

// Opened 是打开界面所需的数据。
type Opened struct {
	Bound  []Bound
	Object *ObjectView
}

// Open 打开动作的界面：求绑定值，并带上任务关联的最新单据。
func (s *Service) Open(ctx context.Context, c Caller, o Origin, action string) (*Opened, error) {
	e, a, err := s.action(action)
	if err != nil {
		return nil, err
	}
	src, err := s.source(ctx, o)
	if err != nil {
		return nil, err
	}
	np, err := s.enabled(src.node, a.Key)
	if err != nil {
		return nil, err
	}
	if err := src.handling(c); err != nil {
		return nil, err
	}
	out := &Opened{Bound: bind(a, np, src.task, c.User)}
	if e.m.Object == nil {
		return out, nil
	}
	obj, err := s.objects.LatestByTask(ctx, e.m.Key, uint64(src.task.ID))
	if errors.Is(err, model.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	out.Object, err = s.view(ctx, c, obj, true)
	return out, err
}

// Invocation 是一次动作调用。
type Invocation struct {
	Origin         Origin
	Action         string
	Input          []byte
	IdemKey        string
	Object         Ref
	ExpectRevision int64
}

// Outcome 是动作的结果。Object 与 Data 至多一个非空。
type Outcome struct {
	Object *ObjectView
	Data   any
}

// 调用记录的结果。
const (
	resultDone     = 1
	resultAccepted = 2
	resultRejected = 3
)

// Invoke 执行动作。*Invalid 与 *Refused 表示请求本身没问题、但业务上不通过。
func (s *Service) Invoke(ctx context.Context, c Caller, in Invocation) (*Outcome, error) {
	e, a, err := s.action(in.Action)
	if err != nil {
		return nil, err
	}
	if c.Agent && (a.Risk == RiskCommit || a.Handler != HandlerRead) {
		return nil, fmt.Errorf("%w: %s 只能由人在界面上操作，AI 只能调用查询动作", task.ErrForbidden, a.Key)
	}
	input := Form{}
	if len(in.Input) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(in.Input)))
		dec.UseNumber()
		if err := dec.Decode(&input); err != nil {
			return nil, fmt.Errorf("%w: input is not a JSON object: %v", ErrBadInput, err)
		}
	}
	if a.Handler == HandlerRead {
		return s.read(ctx, c, e, a, in, input)
	}
	if a.Risk != RiskCommit {
		return nil, fmt.Errorf("%w: %s only opens a view", ErrBadInput, a.Key)
	}
	if in.IdemKey == "" || len(in.IdemKey) > 100 {
		return nil, fmt.Errorf("%w: idem_key is required (max 100 bytes)", ErrBadInput)
	}
	in.IdemKey = c.User + ":" + in.IdemKey // 幂等键按人隔离，猜到别人的键也拿不到别人的单据
	if v, err := s.replay(ctx, c, in); v != nil || err != nil {
		return v, err
	}
	var id uint64
	if a.Handler == HandlerSubmit {
		id, err = s.submit(ctx, c, e, a, in, input)
	} else {
		id, err = s.decide(ctx, c, e, a, in, input)
	}
	if err != nil {
		// 同一个请求并发到达时只有一个成功，其余会因为「已有申请」或「单据已变化」失败：返回成功的那一个
		if v, rerr := s.replay(ctx, c, in); v != nil && rerr == nil {
			return v, nil
		}
		return nil, err
	}
	s.kick(id)
	obj, err := s.objects.FindOne(ctx, id)
	if err != nil {
		return nil, err
	}
	v, err := s.view(ctx, c, obj, true)
	return &Outcome{Object: v}, err
}

// upstream 处理连接器返回的错误：用户能改正的原样返回，其余只写日志，不把内部地址带给前端。
func upstream(ctx context.Context, action string, err error) error {
	var invalid *Invalid
	if err == nil || errors.As(err, &invalid) {
		return err
	}
	logx.WithContext(ctx).Errorf("plugin: %s: %v", action, err)
	return ErrUpstream
}

// read 执行查询类动作。只读绑定值由服务端填入，前端无法借一个任务去查别的客户。
func (s *Service) read(ctx context.Context, c Caller, e *entry, a Action, in Invocation, input Form) (*Outcome, error) {
	var bound []Bound
	switch {
	case in.Origin.TaskID > 0:
		src, err := s.source(ctx, in.Origin)
		if err != nil {
			return nil, err
		}
		if err := src.handling(c); err != nil {
			return nil, err
		}
		np, err := s.enabled(src.node, a.Key)
		// 组件内部用的查询（只在扩展区出现，如下拉选项）不需要 Admin 单独启用，节点用到该插件、且配置完整即可。
		if errors.Is(err, ErrMisconfigured) || (err != nil && (slices.Contains(a.Expose, ExposeTask) || !s.usesUsable(src.node, e.m.Key))) {
			return nil, err
		}
		bound = bind(a, np, src.task, c.User)
	case in.Object.ID != "" && !slices.Contains(a.Expose, ExposeTask):
		if _, err := s.Get(ctx, c, in.Object); err != nil { // 能看单据就能读它的下拉选项
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w: origin or object is required", ErrBadInput)
	}
	form, _ := merge(input, bound)
	data, err := e.Reader.Read(ctx, a.Key, form)
	return &Outcome{Data: data}, upstream(ctx, a.Key, err)
}

// replay 处理重复提交：键相同且内容相同时返回当时的单据，内容不同时拒绝。
func (s *Service) replay(ctx context.Context, c Caller, in Invocation) (*Outcome, error) {
	row, err := s.invocations.FindOneByIdemKey(ctx, in.IdemKey)
	if errors.Is(err, model.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if row.InputHash != in.hash() {
		return nil, fmt.Errorf("%w: idem_key was used for a different request", ErrBadInput)
	}
	obj, err := s.objects.FindOne(ctx, row.ObjectPk)
	if err != nil {
		return nil, err
	}
	v, err := s.view(ctx, c, obj, true)
	return &Outcome{Object: v}, err
}

func (in Invocation) hash() string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%d\n%s/%s\n", in.Action, in.Origin.TaskID, in.Object.Type, in.Object.ID)
	h.Write(in.Input)
	return hex.EncodeToString(h.Sum(nil))
}

// Get 返回单据。申请人、审批任务或来源任务的参与人、task.admin 可以查看。
func (s *Service) Get(ctx context.Context, c Caller, ref Ref) (*ObjectView, error) {
	obj, err := s.find(ctx, ref)
	if err != nil {
		return nil, err
	}
	ok := c.Admin || obj.OwnerId == c.User
	for _, id := range []uint64{obj.FlowTaskId, obj.OriginTaskId} {
		if ok || id == 0 {
			continue
		}
		t, err := s.Tasks.Get(ctx, int64(id))
		if err != nil {
			return nil, err
		}
		if ok, err = s.Tasks.CanView(ctx, t, c.User, c.Admin); err != nil {
			return nil, err
		}
	}
	if !ok {
		return nil, task.ErrForbidden
	}
	return s.view(ctx, c, obj, true)
}

func (s *Service) find(ctx context.Context, ref Ref) (*model.PluginObject, error) {
	for _, e := range s.plugins {
		if e.m.Object == nil || e.m.Object.Type != ref.Type {
			continue
		}
		obj, err := s.objects.FindOneByPluginKeyObjectTypeObjectId(ctx, e.m.Key, ref.Type, ref.ID)
		if err == nil || !errors.Is(err, model.ErrNotFound) {
			return obj, err
		}
	}
	return nil, fmt.Errorf("%w: %s %s", ErrNotFound, ref.Type, ref.ID)
}

// 单据列表的范围。
const (
	ScopeMine     = "mine"
	ScopeReviewed = "reviewed"
	ScopeTask     = "task"
)

// List 返回单据列表，新的在前。
func (s *Service) List(ctx context.Context, c Caller, scope string, taskID int64, pluginKey string, before uint64, limit int) ([]*ObjectView, error) {
	f := model.PluginObjectFilter{PluginKey: pluginKey, Before: before, Limit: limit}
	switch scope {
	case "", ScopeMine:
		f.Owner = c.User
	case ScopeReviewed:
		f.Reviewer = c.User
	case ScopeTask:
		t, err := s.Tasks.Get(ctx, taskID)
		if err != nil {
			return nil, err
		}
		if ok, err := s.Tasks.CanView(ctx, t, c.User, c.Admin); err != nil || !ok {
			return nil, errors.Join(err, task.ErrForbidden)
		}
		f.TaskID = uint64(taskID)
	default:
		return nil, fmt.Errorf("%w: scope must be mine, reviewed or task", ErrBadInput)
	}
	rows, err := s.objects.List(ctx, f)
	if err != nil {
		return nil, err
	}
	out := make([]*ObjectView, 0, len(rows))
	for _, o := range rows {
		v, err := s.view(ctx, c, o, false)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// view 组装单据：状态名、调用人可以执行的动作、历史。
func (s *Service) view(ctx context.Context, c Caller, o *model.PluginObject, history bool) (*ObjectView, error) {
	m := s.Manifest(o.PluginKey)
	if m == nil || m.Object == nil {
		return nil, fmt.Errorf("%w: plugin %s", ErrNotFound, o.PluginKey)
	}
	v := &ObjectView{PluginObject: o, StatusLabel: m.Object.Statuses[o.Status].Label}
	flow, origin, err := s.sources(ctx, o)
	if err != nil {
		return nil, err
	}
	for _, a := range m.Actions {
		if r, ok := rules[a.Handler]; ok && s.allowed(ctx, r, a, o, flow, origin, c) == nil {
			v.Allowed = append(v.Allowed, a.Key)
		}
	}
	if !history {
		return v, nil
	}
	if v.Similar, err = s.similar(ctx, o); err != nil {
		return nil, err
	}
	rows, err := s.invocations.ListByObject(ctx, o.Id)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		label := systemLabels[r.Action]
		if a, ok := m.Action(r.Action); ok {
			label = a.Label
		}
		v.History = append(v.History, Event{Action: r.Action, Label: label, Actor: r.ActorId, Note: r.Message, At: r.CreatedAt})
	}
	return v, nil
}

func decodeData(o *model.PluginObject) (Data, error) {
	var d Data
	dec := json.NewDecoder(strings.NewReader(o.Data))
	dec.UseNumber()
	err := dec.Decode(&d)
	return d, err
}

func encode(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// newID 生成单号：前缀 + 日期 + 8 位随机大写字母数字（去掉易混淆的字符）。
func newID(prefix string, now time.Time) string {
	const set = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = set[int(b[i])%len(set)]
	}
	return prefix + now.In(tasktype.DisplayLoc).Format("060102") + string(b)
}

// nullTime 截断到毫秒：列是 datetime(3)，四舍五入会让刚写入的时间晚于当前时间。
func nullTime(t time.Time) sql.NullTime {
	return sql.NullTime{Time: t.Truncate(time.Millisecond), Valid: !t.IsZero()}
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
