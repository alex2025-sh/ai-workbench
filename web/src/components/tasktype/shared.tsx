// 任务类型配置页与只读详情共用的小工具：问题定位、样例数据、选项文字。
import { Alert } from 'antd';
import type { ActionKey, FieldType, Issue, Manifest, Move, TaskTypeBody, TTNode } from '../../api/types';

export const steps = [
  { key: 'source', title: '数据源', description: '任务从哪里来' },
  { key: 'fields', title: '字段', description: '任务带哪些数据' },
  { key: 'nodes', title: '节点', description: '谁处理、能做什么' },
  { key: 'card', title: '卡片', description: '处理人看到什么' },
] as const;

/** 问题路径 → 步骤下标。 */
export function stepOf(path: string): number {
  if (path.startsWith('fields')) return 1;
  if (path.startsWith('nodes')) return 2;
  if (path.startsWith('card')) return 3;
  return 0; // source、key、name 等基本信息
}

/** 某个路径前缀下的问题。 */
export function issuesAt(issues: Issue[], prefix: string): Issue[] {
  return issues.filter((i) => i.path === prefix || i.path.startsWith(prefix + '.'));
}

export function IssueList({ issues }: { issues: Issue[] }) {
  if (issues.length === 0) return null;
  return (
    <Alert
      type="error"
      showIcon
      style={{ marginBottom: 12 }}
      message={issues.length === 1 ? issues[0].message : `${issues.length} 个问题`}
      description={
        issues.length > 1 ? (
          <ul style={{ margin: 0, paddingInlineStart: 18 }}>
            {issues.map((i, n) => (
              <li key={n}>{i.message}</li>
            ))}
          </ul>
        ) : undefined
      }
    />
  );
}

export const fieldTypeLabel: Record<FieldType, string> = { text: '文本', number: '数字', money: '金额', datetime: '日期时间', enum: '枚举' };
export const piiLabel: Record<string, string> = { mask_middle: '中间打码', hash: '哈希', drop: '不显示' };
export const actionLabel: Record<ActionKey, string> = { close: '已处理', no_response: '无需处理', snooze: '推迟', link: '业务链接', escalate: '升级', return: '退回', transfer: '转交' };
export const actionHelp: Record<ActionKey, string> = {
  close: '任务完结，结果「已处理」',
  no_response: '任务完结，结果「无需处理」',
  snooze: '推迟，到期后回到待处理并重新通知',
  link: '打开业务系统链接，不改变任务状态',
  escalate: '交给下一个节点处理',
  return: '退回上一个节点，必须写原因，交给那个节点上次的处理人',
  transfer: '留在当前节点，交给另一个人（认领节点还可以放回待认领）',
};
export const moveLabel: Record<Move, string> = { stay: '留在当前节点', next: '进入下一个节点', back: '退回上一个节点', close: '任务完结' };

/** 节点上的插件动作：显示名与走向（画布用）。 */
export function pluginChain(n: TTNode, manifests: Manifest[]): { pluginActions: string[]; moves: { label: string; move: string }[] } {
  const pluginActions: string[] = [];
  const moves: { label: string; move: string }[] = [];
  for (const p of n.plugins ?? []) {
    for (const key of p.actions) {
      const a = manifests.find((m) => m.key === p.plugin)?.actions.find((x) => x.key === key);
      if (!a) continue;
      pluginActions.push(a.label);
      const move = a.outcome && p.on?.[a.outcome];
      if (move && move !== 'stay') moves.push({ label: a.label, move });
      const obj = manifests.find((m) => m.key === p.plugin)?.object;
      if (a.handler === 'request:submit' && obj) {
        // 单据结束时的走向，如发放成功后完结（与后端 plugin.Labels 一致）
        for (const o of phaseOutcomes) {
          const m = p.on?.[o.value];
          if (m && m !== 'stay') moves.push({ label: `${obj.name}${o.label}`, move: m });
        }
      }
    }
  }
  return { pluginActions, moves };
}

/** 单据结束时的结果，与后端 plugin.PhaseOutcomes 一致。发起申请的节点可以按它们配置任务走向。 */
export const phaseOutcomes = [
  { value: 'succeeded', label: '成功' },
  { value: 'partial', label: '部分失败' },
  { value: 'failed', label: '失败' },
  { value: 'canceled', label: '撤回' },
];
export const allActions: ActionKey[] = ['close', 'no_response', 'snooze', 'link', 'escalate', 'return', 'transfer'];

/** 一行样例数据：优先用试跑 SQL 的第一行，否则按字段类型生成。 */
export function sampleValues(body: TaskTypeBody, row?: Record<string, unknown>): { key: string; values: Record<string, unknown> } {
  if (row) {
    const { key, ...values } = row;
    return { key: String(key ?? ''), values };
  }
  const values: Record<string, unknown> = {};
  for (const f of body.fields) {
    switch (f.type) {
      case 'number':
        values[f.name] = '3';
        break;
      case 'money':
        values[f.name] = '12345.60';
        break;
      case 'datetime':
        values[f.name] = String(Date.now() - 3_600_000);
        break;
      case 'enum':
        values[f.name] = f.options?.[0]?.value ?? '';
        break;
      default:
        values[f.name] = f.label ? `示例${f.label}` : 'sample';
    }
  }
  return { key: 'KEY-001', values };
}

/** 分配器的一行说明（画布与只读视图）。 */
export function assigneeText(body: TaskTypeBody, a: TaskTypeBody['nodes'][number]['assignee']): string {
  if (a.kind === 'relation') {
    const f = body.fields.find((x) => x.name === a.field);
    return `业务关系 ${a.relation || '?'}（${f?.label || a.field || '?'}）→ 兜底 ${a.fallback || '?'}`;
  }
  if (a.kind === 'field') {
    const f = body.fields.find((x) => x.name === a.field);
    return `字段「${f?.label || a.field || '?'}」里的人 → 兜底 ${a.fallback || '?'}`;
  }
  if (a.kind === 'claim') {
    return `群 ${a.chat || '?'} 认领${a.remind_after ? `，${a.remind_after} 无人认领再提醒` : ''}`;
  }
  const n = a.users?.length ?? 0;
  return n === 0 ? '随机：未填候选人' : n === 1 ? a.users![0] : `${n} 人中随机：${a.users!.join('、')}`;
}
