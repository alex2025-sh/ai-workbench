// 第 3 步：人工节点链。画布显示 start → 节点 → end，连线由动作生成（escalate 连下一个节点，close / no_response 连 end），
// 不能手画；点节点在下方编辑：名称、处理人（业务关系 + 兜底人 / 一批人中随机 / 群里认领）、可用的动作、业务链接、推迟时长、是否发 Lark。
// 节点 id 由前端自动生成且不展示：任务行记录所在节点的 id，改名、调整顺序都不影响在途任务。
import { ArrowLeftOutlined, ArrowRightOutlined, DeleteOutlined } from '@ant-design/icons';
import { Button, Card, Checkbox, Col, Descriptions, Empty, Form, Input, Popconfirm, Radio, Row, Select, Space, Switch, Table, Tag, Tooltip, Typography } from 'antd';
import { useEffect, useState } from 'react';
import { catalogApi, taskTypeApi } from '../../api/services';
import type { ActionKey, Issue, PluginLaunch, TaskTypeBody, TTAssignee, TTNode } from '../../api/types';
import { plugins } from '../../plugins';
import { ChainCanvas } from '../ChainCanvas';
import { actionHelp, actionLabel, allActions, approvalActions, assigneeText, issuesAt, IssueList, pluginActions } from './shared';

const snoozeChoices = ['30m', '1h', '2h', '4h', '1d', '3d', '7d'];
const snoozeText = (d: string) => d.replace('m', ' 分钟').replace('h', ' 小时').replace('d', ' 天');

/** 节点 id：n_ + 6 位随机 base36，与已有节点不重复。 */
export function newNodeId(taken: string[]): string {
  for (;;) {
    const id = `n_${Math.random().toString(36).slice(2, 8).padEnd(6, '0')}`;
    if (!taken.includes(id)) return id;
  }
}

const emptyAssignee = (kind: TTAssignee['kind'], relations: string[]): TTAssignee =>
  kind === 'relation'
    ? { kind, relation: relations[0] ?? '', field: '', fallback: '' }
    : kind === 'claim'
      ? { kind, chat: '', remind_after: '2h' }
      : { kind, users: [], strategy: 'random' };

const remindChoices = ['', '30m', '1h', '2h', '4h', '1d'];

function newNode(taken: string[]): TTNode {
  return { id: newNodeId(taken), name: '新节点', assignee: emptyAssignee('pool', []), actions: ['close', 'transfer'], lark: true };
}

const pairs = (m?: Record<string, unknown>) => Object.entries(m ?? {}).map(([k, v]) => `${k}=${String(v)}`).join('\n');
const parsePairs = (text: string): Record<string, string> =>
  Object.fromEntries(text.split('\n').map((l) => l.trim()).filter((l) => l.includes('=')).map((l) => [l.slice(0, l.indexOf('=')).trim(), l.slice(l.indexOf('=') + 1).trim()]));

const modes = [
  { value: 'create', label: 'create（发起）' },
  { value: 'review', label: 'review（核对、修改）' },
  { value: 'approve', label: 'approve（审批）' },
];

const emailLike = /^[^\s@]+@[^\s@]+$/;

export function NodesStep(props: { body: TaskTypeBody; onChange?: (b: TaskTypeBody) => void; issues: Issue[]; selected?: string; onSelect?: (id?: string) => void }) {
  const { body, onChange } = props;
  const ro = !onChange;
  const [relations, setRelations] = useState<string[]>([]);
  const [callouts, setCallouts] = useState<string[]>([]);
  const [types, setTypes] = useState<{ value: string; label: string }[]>([]);
  const [sel, setSel] = useState<string | undefined>(props.selected ?? (ro ? undefined : body.nodes[0]?.id));
  useEffect(() => setSel((s) => props.selected ?? s), [props.selected]);
  useEffect(() => {
    if (ro) return;
    catalogApi.relations().then((r) => setRelations(r.names), () => undefined);
    catalogApi.callouts().then((r) => setCallouts(r.names), () => undefined);
    taskTypeApi.list().then((r) => setTypes(r.items.filter((x) => x.latest_version > 0).map((x) => ({ value: x.key, label: `${x.name}（${x.key}）` }))), () => undefined);
  }, [ro]);

  const nodes = body.nodes;
  const idx = nodes.findIndex((n) => n.id === sel);
  const node = idx >= 0 ? nodes[idx] : undefined;
  const setNodes = (ns: TTNode[]) => onChange?.({ ...body, nodes: ns });
  const update = (patch: Partial<TTNode>) => setNodes(nodes.map((n, i) => (i === idx ? { ...n, ...patch } : n)));
  const select = (id?: string) => {
    setSel(id);
    props.onSelect?.(id);
  };
  const move = (d: number) => {
    const ns = [...nodes];
    [ns[idx], ns[idx + d]] = [ns[idx + d], ns[idx]];
    // 移到最后的节点不能再升级
    setNodes(ns.map((n, i) => (i === ns.length - 1 ? { ...n, actions: n.actions.filter((a) => a !== 'escalate') } : n)));
  };
  const toggleAction = (a: ActionKey, on: boolean) => {
    const actions = on ? allActions.filter((x) => x === a || node!.actions.includes(x)) : node!.actions.filter((x) => x !== a);
    const patch: Partial<TTNode> = { actions };
    if (a === 'link') patch.link = on ? node!.link ?? { label: '打开业务系统', url: '' } : undefined;
    if (a === 'snooze' && !on) patch.snooze = undefined;
    if (a === 'create_task') patch.create = on ? node!.create ?? { task_type: '', fields: {} } : undefined;
    if (!actions.some((x) => pluginActions.includes(x))) patch.plugin = undefined;
    else if (!node!.plugin)
      patch.plugin = {
        label: actionLabel[a],
        launch: { pluginKey: Object.keys(plugins)[0], input: { mode: a === 'create_task' ? 'create' : a === 'approve' || a === 'reject' ? 'approve' : 'review' }, requiresAiTarget: false },
      };
    update(patch);
  };

  const setLaunch = (patch: Partial<PluginLaunch>) => update({ plugin: { ...node!.plugin!, launch: { ...node!.plugin!.launch, ...patch } } });

  const approval = nodes.some((n) => n.actions.some((x) => approvalActions.includes(x)));
  const canvas = (
    <ChainCanvas
      height={240}
      selected={sel}
      onSelect={select}
      onAdd={
        ro
          ? undefined
          : () => {
              const n = newNode(nodes.map((x) => x.id));
              // 原来的最后一个节点现在可以升级到新节点
              setNodes([...nodes, n]);
              select(n.id);
            }
      }
      nodes={nodes.map((n, i) => ({
        id: n.id,
        name: n.name,
        assignee: assigneeText(body, n.assignee),
        actions: n.actions,
        lark: n.lark,
        issue: issuesAt(props.issues, `nodes.${i}`).length > 0,
      }))}
    />
  );

  if (ro) {
    return (
      <Card size="small" title={`节点（${nodes.length}）`}>
        {canvas}
        {body.on_approved && <Typography.Paragraph style={{ margin: '12px 0 0' }}>全部通过后自动调用 <Typography.Text code>{body.on_approved}</Typography.Text></Typography.Paragraph>}
        <Table<TTNode>
          style={{ marginTop: 12 }}
          size="small"
          pagination={false}
          rowKey="id"
          dataSource={nodes}
          scroll={{ x: 'max-content' }}
          columns={[
            { title: '节点', render: (_, n) => <b>{n.name}</b> },
            { title: '处理人', render: (_, n) => assigneeText(body, n.assignee) },
            {
              title: '动作',
              render: (_, n) => (
                <Space size={[4, 4]} wrap>
                  {n.actions.map((a) => (
                    <Tooltip key={a} title={a === 'link' ? n.link?.url : a === 'create_task' ? `创建 ${n.create?.task_type}` : a === 'snooze' ? (n.snooze?.length ? n.snooze : ['1h', '4h', '1d']).map(snoozeText).join('、') : actionHelp[a]}>
                      <Tag>{a === 'link' ? n.link?.label : actionLabel[a]}</Tag>
                    </Tooltip>
                  ))}
                </Space>
              ),
            },
            { title: '前端插件', render: (_, n) => (n.plugin ? <Tooltip title={<pre style={{ margin: 0, fontSize: 12, whiteSpace: 'pre-wrap' }}>{JSON.stringify(n.plugin.launch, null, 2)}</pre>}><Tag>{n.plugin.label} · {n.plugin.launch.pluginKey}</Tag></Tooltip> : '—') },
            { title: 'Lark 通知', render: (_, n) => (n.lark ? '是' : '否') },
          ]}
        />
      </Card>
    );
  }

  const nodeIssues = idx >= 0 ? issuesAt(props.issues, `nodes.${idx}`) : [];
  const fieldOptions = body.fields.map((f) => ({ value: f.name, label: f.label ? `${f.label}（${f.name}）` : f.name }));
  const a = node?.assignee;
  return (
    <Card size="small" title={`节点（${nodes.length}）`}>
      <IssueList issues={issuesAt(props.issues, 'nodes').filter((i) => !/^nodes\.\d/.test(i.path))} />
      <Typography.Paragraph type="secondary">
        任务创建时进入第一个节点；「升级」交给下一个节点，「已处理 / 无需处理」结束任务。点击节点在下方编辑，右上角添加节点。
      </Typography.Paragraph>
      {canvas}
      {(approval || body.on_approved) && (
        <>
          <IssueList issues={issuesAt(props.issues, 'on_approved')} />
          <Form.Item label="全部通过后自动调用" tooltip="最后一级通过后任务就结束，再在后台调用外部接口；失败会自动重试，仍不成功时通知提交人和审批人" style={{ margin: '12px 0 0', maxWidth: 460 }}>
            <Select
              value={body.on_approved ?? ''}
              onChange={(v) => onChange?.({ ...body, on_approved: v || undefined })}
              options={[{ value: '', label: '不调用' }, ...callouts.map((c) => ({ value: c, label: c }))]}
            />
          </Form.Item>
        </>
      )}
      {!node ? (
        <Empty style={{ marginTop: 24 }} description="点击画布中的节点进行编辑" />
      ) : (
        <Row gutter={24} style={{ marginTop: 16 }}>
          <Col xs={24} lg={14}>
            <IssueList issues={nodeIssues} />
            <Form layout="vertical">
              <Form.Item label="节点名称" style={{ marginBottom: 12, maxWidth: 320 }}>
                <Input value={node.name} onChange={(e) => update({ name: e.target.value })} placeholder="如：RM 跟进" />
              </Form.Item>
              <Form.Item label="处理人" style={{ marginBottom: 12 }}>
                <Radio.Group
                  value={a!.kind}
                  optionType="button"
                  onChange={(e) => update({ assignee: emptyAssignee(e.target.value, relations) })}
                  options={[
                    { value: 'relation', label: '按业务关系' },
                    { value: 'pool', label: '一批人中随机' },
                    { value: 'claim', label: '群里认领' },
                  ]}
                />
              </Form.Item>
              {a!.kind === 'relation' ? (
                <Space wrap align="start">
                  <Form.Item label="业务关系" tooltip="如 vip_rm：VIP 用户 → 专属 RM" style={{ marginBottom: 12, width: 160 }}>
                    <Select value={a!.relation || undefined} onChange={(v) => update({ assignee: { ...a!, relation: v } })} options={relations.map((r) => ({ value: r, label: r }))} />
                  </Form.Item>
                  <Form.Item label="按哪个字段查" style={{ marginBottom: 12, width: 200 }}>
                    <Select value={a!.field || undefined} onChange={(v) => update({ assignee: { ...a!, field: v } })} options={fieldOptions} />
                  </Form.Item>
                  <Form.Item
                    label="查不到时交给"
                    tooltip="兜底人：业务关系里查不到处理人时，任务交给这个人"
                    validateStatus={a!.fallback && !emailLike.test(a!.fallback) ? 'warning' : undefined}
                    help={a!.fallback && !emailLike.test(a!.fallback) ? '请填写邮箱' : undefined}
                    style={{ marginBottom: 12, width: 260 }}
                  >
                    <Input value={a!.fallback} onChange={(e) => update({ assignee: { ...a!, fallback: e.target.value.trim() } })} placeholder="lead@example.com" />
                  </Form.Item>
                </Space>
              ) : a!.kind === 'claim' ? (
                <Space wrap align="start">
                  <Form.Item label="Lark 群" tooltip="进入节点时把卡片发到这个群；任何人打开链接后都可以认领，先到先得" style={{ marginBottom: 12, width: 260 }}>
                    <Input value={a!.chat} onChange={(e) => update({ assignee: { ...a!, chat: e.target.value.trim() } })} placeholder="群 chat_id，如 oc_vip_review" />
                  </Form.Item>
                  <Form.Item label="无人认领时" tooltip="超过这个时间仍没人认领，再提醒一次群（不会自动升级）" style={{ marginBottom: 12, width: 200 }}>
                    <Select
                      value={a!.remind_after ?? ''}
                      onChange={(v: string) => update({ assignee: { ...a!, remind_after: v || undefined } })}
                      options={remindChoices.map((c) => ({ value: c, label: c ? `${snoozeText(c)}后再提醒` : '不再提醒' }))}
                    />
                  </Form.Item>
                </Space>
              ) : (
                <Form.Item
                  label="候选人"
                  tooltip="进入节点时从中随机选一人处理；输入邮箱后回车，可填多人"
                  style={{ marginBottom: 12, maxWidth: 520 }}
                >
                  <Select
                    mode="tags"
                    open={false}
                    tokenSeparators={[',', '，', ' ', ';']}
                    value={a!.users ?? []}
                    onChange={(v: string[]) => update({ assignee: { ...a!, users: [...new Set(v.map((x) => x.trim()).filter(Boolean))], strategy: 'random' } })}
                    placeholder="reviewer.dave@example.com, reviewer.erin@example.com"
                    tagRender={({ label, closable, onClose, value }) => (
                      <Tag closable={closable} onClose={onClose} color={emailLike.test(String(value)) ? undefined : 'warning'} style={{ marginInlineEnd: 4 }}>
                        {label}
                      </Tag>
                    )}
                  />
                </Form.Item>
              )}
              <Form.Item label="处理人可以" style={{ marginBottom: 12 }}>
                <Space direction="vertical" size={4}>
                  {allActions.map((key) => {
                    const disabled = key === 'escalate' && idx === nodes.length - 1;
                    return (
                      <Checkbox key={key} checked={node.actions.includes(key)} disabled={disabled} onChange={(e) => toggleAction(key, e.target.checked)}>
                        {actionLabel[key]}
                        {approvalActions.includes(key) && <Tag style={{ marginInlineStart: 6 }}>审批流</Tag>}
                        <Typography.Text type="secondary" style={{ marginInlineStart: 8, fontSize: 12 }}>
                          {disabled ? '最后一个节点不能升级' : key === 'escalate' ? `交给「${nodes[idx + 1]?.name}」` : actionHelp[key]}
                        </Typography.Text>
                      </Checkbox>
                    );
                  })}
                </Space>
              </Form.Item>
              {node.actions.includes('link') && (
                <Space wrap align="start">
                  <Form.Item label="链接按钮文字" style={{ marginBottom: 12, width: 160 }}>
                    <Input value={node.link?.label} onChange={(e) => update({ link: { url: node.link?.url ?? '', label: e.target.value } })} />
                  </Form.Item>
                  <Form.Item label="链接地址" tooltip="可用字段占位，如 {appeal_id}" style={{ marginBottom: 12, width: 380 }}>
                    <Input value={node.link?.url} onChange={(e) => update({ link: { label: node.link?.label ?? '', url: e.target.value } })} placeholder="https://.../{appeal_id}" />
                  </Form.Item>
                </Space>
              )}
              {node.create && (
                <Space wrap align="start">
                  <Form.Item label="创建哪个任务" tooltip="只能选已发布的审批流" style={{ marginBottom: 12, width: 260 }}>
                    <Select value={node.create.task_type || undefined} options={types} onChange={(v) => update({ create: { ...node.create!, task_type: v } })} placeholder="选择任务类型" />
                  </Form.Item>
                  <Form.Item label="带过去的字段" tooltip="每行一个：新任务的字段=默认值，可用 {字段名} 占位" style={{ marginBottom: 12, width: 300 }}>
                    <Input.TextArea key={`${node.id}-create`} autoSize={{ minRows: 2, maxRows: 8 }} defaultValue={pairs(node.create.fields)} onBlur={(e) => update({ create: { ...node.create!, fields: parsePairs(e.target.value) } })} placeholder="uid={uid}" />
                  </Form.Item>
                </Space>
              )}
              {node.plugin && (
                <Card size="small" title="前端插件" style={{ marginBottom: 12 }}>
                  <Space wrap align="start">
                    <Form.Item label="按钮文字" style={{ marginBottom: 12, width: 140 }}>
                      <Input value={node.plugin.label} onChange={(e) => update({ plugin: { ...node.plugin!, label: e.target.value } })} />
                    </Form.Item>
                    <Form.Item label="插件" style={{ marginBottom: 12, width: 180 }}>
                      <Select value={node.plugin.launch.pluginKey} options={Object.keys(plugins).map((k) => ({ value: k, label: k }))} onChange={(v) => setLaunch({ pluginKey: v })} />
                    </Form.Item>
                    <Form.Item label="mode" style={{ marginBottom: 12, width: 190 }}>
                      <Select value={node.plugin.launch.input?.mode as string} options={modes} onChange={(v) => setLaunch({ input: { ...node.plugin!.launch.input, mode: v } })} />
                    </Form.Item>
                  </Space>
                  <Form.Item label="业务透传参数" tooltip="每行一个：参数=值，可用 {字段名} 占位；连同 mode 一起放进 input" style={{ marginBottom: 12, maxWidth: 380 }}>
                    <Input.TextArea
                      key={`${node.id}-input`}
                      autoSize={{ minRows: 1, maxRows: 6 }}
                      defaultValue={pairs(Object.fromEntries(Object.entries(node.plugin.launch.input ?? {}).filter(([k]) => k !== 'mode')))}
                      onBlur={(e) => setLaunch({ input: { ...(node.plugin!.launch.input?.mode ? { mode: node.plugin!.launch.input.mode } : {}), ...parsePairs(e.target.value) } })}
                      placeholder="uid={uid}"
                    />
                  </Form.Item>
                  <Space wrap align="start">
                    <Form.Item label="提交后" tooltip="把结果交给 AI 对话框；没有 AI 对话框时忽略" style={{ marginBottom: 0, width: 200 }}>
                      <Select
                        value={node.plugin.launch.eventPolicies?.submitted?.mode ?? ''}
                        options={[{ value: '', label: '不通知 AI' }, { value: 'send', label: '直接发给 AI' }, { value: 'draft', label: '填进 AI 输入框' }]}
                        onChange={(v) => {
                          const { submitted, ...rest } = node.plugin!.launch.eventPolicies ?? {};
                          setLaunch({ eventPolicies: v ? { ...rest, submitted: { mode: v as 'send' | 'draft', contextType: submitted?.contextType ?? '' } } : rest });
                        }}
                      />
                    </Form.Item>
                    {node.plugin.launch.eventPolicies?.submitted && (
                      <Form.Item label="contextType" style={{ marginBottom: 0, width: 220 }}>
                        <Input
                          value={node.plugin.launch.eventPolicies.submitted.contextType}
                          onChange={(e) => setLaunch({ eventPolicies: { ...node.plugin!.launch.eventPolicies, submitted: { ...node.plugin!.launch.eventPolicies!.submitted, contextType: e.target.value.trim() } } })}
                        />
                      </Form.Item>
                    )}
                    <Form.Item label="requiresAiTarget" tooltip="有 AI 对话框时才生效" style={{ marginBottom: 0 }}>
                      <Switch checked={!!node.plugin.launch.requiresAiTarget} onChange={(v) => setLaunch({ requiresAiTarget: v })} />
                    </Form.Item>
                  </Space>
                </Card>
              )}
              {node.actions.includes('snooze') && (
                <Form.Item label="推迟时长" style={{ marginBottom: 12 }}>
                  <Checkbox.Group
                    value={node.snooze?.length ? node.snooze : ['1h', '4h', '1d']}
                    onChange={(v) => update({ snooze: (v as string[]).length ? (snoozeChoices.filter((c) => (v as string[]).includes(c))) : undefined })}
                    options={snoozeChoices.map((c) => ({ value: c, label: snoozeText(c) }))}
                  />
                </Form.Item>
              )}
              <Form.Item label="Lark 通知" tooltip={a!.kind === 'claim' ? '认领节点进入时总是发到群；这里控制转交、推迟到期时是否私聊处理人' : '分配到人、转交、推迟到期时私聊处理人'} style={{ marginBottom: 12 }}>
                <Switch checked={!!node.lark} onChange={(v) => update({ lark: v })} />
              </Form.Item>
            </Form>
          </Col>
          <Col xs={24} lg={10}>
            <Descriptions size="small" column={1} bordered title="节点" items={[
              { key: 'p', label: '位置', children: `第 ${idx + 1} / ${nodes.length} 个` },
              { key: 'n', label: '下一个', children: nodes[idx + 1]?.name ?? '— (最后一个)' },
            ]} />
            <Space style={{ marginTop: 12 }}>
              <Button icon={<ArrowLeftOutlined />} disabled={idx === 0} onClick={() => move(-1)}>前移</Button>
              <Button icon={<ArrowRightOutlined />} disabled={idx === nodes.length - 1} onClick={() => move(1)}>后移</Button>
              <Popconfirm title="删除这个节点？" okText="删除" cancelText="取消" disabled={nodes.length === 1}
                onConfirm={() => {
                  const ns = nodes.filter((_, i) => i !== idx);
                  setNodes(ns.map((n, i) => (i === ns.length - 1 ? { ...n, actions: n.actions.filter((x) => x !== 'escalate') } : n)));
                  select(ns[Math.max(0, idx - 1)]?.id);
                }}>
                <Button danger icon={<DeleteOutlined />} disabled={nodes.length === 1}>删除</Button>
              </Popconfirm>
            </Space>
          </Col>
        </Row>
      )}
    </Card>
  );
}
