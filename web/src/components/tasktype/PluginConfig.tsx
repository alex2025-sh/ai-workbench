// 节点上的插件配置：启用哪些动作、参数从哪里取、动作完成后任务怎么走。
// 选项全部来自插件清单，新插件登记后不用改这个页面。
import { DeleteOutlined } from '@ant-design/icons';
import { Button, Card, Checkbox, Empty, Input, Select, Space, Tooltip, Typography } from 'antd';
import type { BindFrom, Issue, Manifest, Move, TaskTypeBody, TTBinding, TTNode, TTNodePlugin } from '../../api/types';
import { useHost } from '../../plugin-host/PluginHost';
import { IssueList, issuesAt, moveLabel, phaseOutcomes } from './shared';

const sources: { value: BindFrom | ''; label: string }[] = [
  { value: '', label: '由用户填写' },
  { value: 'field', label: '任务字段' },
  { value: 'template', label: '文字模板' },
  { value: 'const', label: '固定值' },
  { value: 'user', label: '当前操作人' },
];

/** 可以由 Admin 启用的动作：任务按钮，以及会推动任务的审批动作。组件内部的查询、申请人自己的撤回不用配置。 */
// 节点上可以勾选的动作。重提、撤回跟着「申请」一起出现在扩展区里，不需要单独启用
const followUps = ['request:resubmit', 'request:withdraw'];
const configurable = (m: Manifest) => m.actions.filter((a) => (a.expose.includes('task') || a.outcome) && !followUps.includes(a.handler));

export function PluginConfig(props: { body: TaskTypeBody; node: TTNode; index: number; issues: Issue[]; onChange: (plugins: TTNodePlugin[] | undefined) => void }) {
  const { body, node, index } = props;
  const { manifests } = useHost();
  const list = node.plugins ?? [];
  const set = (i: number, patch: Partial<TTNodePlugin>) => props.onChange(list.map((p, j) => (j === i ? { ...p, ...patch } : p)));
  const remove = (i: number) => {
    const rest = list.filter((_, j) => j !== i);
    props.onChange(rest.length ? rest : undefined);
  };
  const rest = manifests.filter((m) => !list.some((p) => p.plugin === m.key));
  const last = index === body.nodes.length - 1;

  return (
    <Space direction="vertical" size={12} style={{ width: '100%' }}>
      {list.map((p, i) => {
        const m = manifests.find((x) => x.key === p.plugin);
        if (!m) return <Typography.Text key={p.plugin} type="danger">插件 {p.plugin} 不存在 <Button size="small" onClick={() => remove(i)}>移除</Button></Typography.Text>;
        const enabled = m.actions.filter((a) => p.actions.includes(a.key));
        const params = enabled.flatMap((a) => a.params ?? []);
        // 动作的结果；发起申请的节点还能按单据的最终结果配置走向（如发放成功后完结任务）
        const submits = !!m.object && enabled.some((a) => a.handler === 'request:submit');
        const outcomes: { key: string; label: string; outcome: string }[] = [
          ...enabled.filter((a) => a.outcome).map((a) => ({ key: a.key, label: `「${a.label}」后`, outcome: a.outcome! })),
          ...(submits ? phaseOutcomes.map((o) => ({ key: o.value, label: `${m.object!.name}${o.label}后`, outcome: o.value })) : []),
        ];
        const bind = (name: string, b?: TTBinding) => {
          const next = { ...p.bind };
          if (b) next[name] = b;
          else delete next[name];
          set(i, { bind: Object.keys(next).length ? next : undefined });
        };
        const toggle = (key: string, on: boolean) => {
          const actions = m.actions.map((a) => a.key).filter((k) => (k === key ? on : p.actions.includes(k)));
          const still = m.actions.filter((a) => actions.includes(a.key));
          // 去掉动作时一并清理它的绑定与走向，否则发布校验会报引用不存在
          const keepBind = Object.entries(p.bind ?? {}).filter(([n]) => still.some((a) => a.params?.some((x) => x.name === n)));
          const stillSubmits = !!m.object && still.some((a) => a.handler === 'request:submit');
          const keepOn = Object.entries(p.on ?? {}).filter(([o]) => still.some((a) => a.outcome === o) || (stillSubmits && phaseOutcomes.some((x) => x.value === o)));
          set(i, { actions, bind: keepBind.length ? Object.fromEntries(keepBind) : undefined, on: keepOn.length ? Object.fromEntries(keepOn) : undefined });
        };
        return (
          <Card key={p.plugin} size="small" title={m.name} data-plugin-config={m.key}
            extra={<Button type="text" size="small" icon={<DeleteOutlined />} onClick={() => remove(i)}>移除</Button>}>
            <IssueList issues={issuesAt(props.issues, `nodes.${index}.plugins.${i}`)} />
            {m.description && <Typography.Paragraph type="secondary">{m.description}</Typography.Paragraph>}
            <Space wrap>
              {configurable(m).map((a) => (
                <Checkbox key={a.key} checked={p.actions.includes(a.key)} onChange={(e) => toggle(a.key, e.target.checked)}>{a.label}</Checkbox>
              ))}
            </Space>
            {params.length > 0 && (
              <>
                <Typography.Title level={5} style={{ fontSize: 14, marginTop: 16 }}>数据绑定</Typography.Title>
                {params.map((pr) => {
                  const b = p.bind?.[pr.name];
                  return (
                    <div key={pr.name} style={{ display: 'grid', gridTemplateColumns: '96px 116px minmax(0, 1fr) auto', gap: 8, alignItems: 'center', marginBottom: 8 }}>
                      <Tooltip title={pr.description}><span>{pr.required && <Typography.Text type="danger">* </Typography.Text>}{pr.label}</span></Tooltip>
                      <Select<BindFrom | ''> size="small" aria-label={`${pr.label}的来源`} value={b?.from ?? ''} popupMatchSelectWidth={false}
                        options={pr.required ? sources.filter((s) => s.value) : sources} placeholder="选择来源"
                        onChange={(from) => bind(pr.name, from ? { from, value: from === 'user' ? undefined : '', editable: b?.editable } : undefined)} />
                      {b?.from === 'field' ? (
                        <Select size="small" aria-label={`${pr.label}取哪个字段`} value={b.value || undefined} placeholder="选择字段"
                          options={body.fields.map((f) => ({ value: f.name, label: f.label ? `${f.label}（${f.name}）` : f.name }))} onChange={(value) => bind(pr.name, { ...b, value })} />
                      ) : b?.from === 'const' || b?.from === 'template' ? (
                        <Input size="small" aria-label={`${pr.label}的内容`} value={b.value} placeholder={b.from === 'template' ? '可用 {字段名}' : '固定值'} onChange={(e) => bind(pr.name, { ...b, value: e.target.value })} />
                      ) : <span />}
                      {b ? (
                        <Tooltip title="不勾选时只读，用户改不了；勾选后只作为默认值">
                          <Checkbox checked={!!b.editable} onChange={(e) => bind(pr.name, { ...b, editable: e.target.checked || undefined })}>可修改</Checkbox>
                        </Tooltip>
                      ) : <span />}
                    </div>
                  );
                })}
              </>
            )}
            {outcomes.length > 0 && (
              <>
                <Typography.Title level={5} style={{ fontSize: 14, marginTop: 16 }}>完成后任务怎么走</Typography.Title>
                {outcomes.map((a) => (
                  <div key={a.key} style={{ display: 'flex', gap: 8, alignItems: 'center', marginBottom: 8 }}>
                    <span style={{ width: 140 }}>{a.label}</span>
                    <Select<Move> size="small" aria-label={a.label} style={{ width: 180 }} value={p.on?.[a.outcome] ?? 'stay'} onChange={(v) => set(i, { on: { ...p.on, [a.outcome]: v } })}
                      options={(Object.keys(moveLabel) as Move[]).map((v) => ({ value: v, label: moveLabel[v], disabled: (v === 'next' && last) || (v === 'back' && index === 0) }))} />
                  </div>
                ))}
              </>
            )}
          </Card>
        );
      })}
      {list.length === 0 && manifests.length === 0 && <Empty description="没有可用的插件" />}
      {rest.length > 0 && (
        <Select<string> aria-label="添加插件" style={{ width: 240 }} placeholder="添加插件" value={null as unknown as string}
          options={rest.map((m) => ({ value: m.key, label: m.name }))}
          onChange={(key) => {
            const m = manifests.find((x) => x.key === key)!;
            const first = m.actions.find((a) => a.expose.includes('task'))!;
            // 参数先按同名字段自动绑定，没有同名字段的留给配置人员选
            const bind: Record<string, TTBinding> = {};
            for (const pr of first.params ?? []) {
              if (body.fields.some((f) => f.name === pr.name)) bind[pr.name] = { from: 'field', value: pr.name };
            }
            props.onChange([...list, { plugin: key, actions: [first.key], bind: Object.keys(bind).length ? bind : undefined }]);
          }} />
      )}
    </Space>
  );
}
