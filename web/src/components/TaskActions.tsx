// 任务上的操作按钮，任务卡片与详情页共用。按钮来自服务端返回的 TaskSummary：
// 认领 / 开始处理 / 转交由 can_* 决定；节点动作由 actions 决定（服务端已按调用人过滤）。权限以服务端校验为准。
//
// - 认领：待认领的任务任何人都可以认领，先到先得；被别人抢先时提示并刷新；
// - 已处理、无需处理：二次确认；
// - 推迟：选择时长（节点配置的选项）；
// - 升级：弹窗填写备注，显示升级到哪个节点；
// - 业务链接：新窗口打开，不改变任务状态；
// - 插件动作：在右侧扩展区打开，真正的提交在扩展区里进行；
// - 转交：同一节点内交给另一个人，认领节点还可以放回待认领；必须写原因。
import { DownOutlined, ExportOutlined, MoreOutlined } from '@ant-design/icons';
import { App as AntApp, Button, Dropdown, Form, Input, Modal, Radio, Tooltip } from 'antd';
import type { MenuProps } from 'antd';
import { useState, type ReactNode } from 'react';
import { ApiError } from '../api/client';
import { taskApi } from '../api/services';
import type { ActionOption, TaskSummary } from '../api/types';
import { fmtDuration } from '../format';
import { useHost } from '../plugin-host/PluginHost';

type Change = 'claimed' | 'started' | 'acted' | 'transferred';

interface Op {
  key: string;
  label: string;
  primary?: boolean;
  danger?: boolean;
  icon?: ReactNode;
  run?: () => void; // 直接执行
  menu?: MenuProps['items']; // 二级选择（推迟时长）
  onMenu?: (key: string) => void;
  tooltip?: string;
  disabled?: boolean; // 不可用，原因放在 tooltip
}

export function TaskActions(props: {
  task: TaskSummary;
  /** card：卡片底部，最多直接显示 inline 个，其余收进「更多」；detail：全部平铺。 */
  layout: 'card' | 'detail';
  inline?: number;
  onChanged: (change: Change) => void;
  extra?: ReactNode;
}) {
  const t = props.task;
  const { message } = AntApp.useApp();
  const { openAction } = useHost();
  const [busy, setBusy] = useState<string>();
  const [escalate, setEscalate] = useState<ActionOption>();
  const [back, setBack] = useState<ActionOption>();
  const [note, setNote] = useState('');
  const [transfer, setTransfer] = useState<{ open: boolean; release: boolean; to: string; reason: string }>({ open: false, release: false, to: '', reason: '' });

  const exec = async (key: string, label: string, fn: () => Promise<unknown>, change: Change) => {
    setBusy(key);
    try {
      await fn();
      message.success(`${label}成功`);
      props.onChanged(change);
      return true;
    } catch (e) {
      // 任务已被别人处理或已离开当前节点：提示后刷新
      const stale = e instanceof ApiError && ['Aborted', 'FailedPrecondition'].includes(e.code);
      message[stale ? 'warning' : 'error'](e instanceof ApiError ? `${label}失败：${e.message}` : String(e));
      if (stale) props.onChanged(change);
      return false;
    } finally {
      setBusy(undefined);
    }
  };

  const act = (o: ActionOption, extra: { snooze_ms?: string; note?: string } = {}) =>
    exec(o.key, o.label, () => taskApi.act({ id: t.id, action: o.key, expect_node: t.node_id, ...extra }), 'acted');

  const confirm = (o: ActionOption, content: string) =>
    Modal.confirm({ title: `确认「${o.label}」？`, content, okText: '确认', cancelText: '取消', onOk: () => act(o) });

  const ops: Op[] = [];
  if (t.can_claim) {
    ops.push({
      key: 'claim',
      label: '认领',
      primary: true,
      tooltip: '认领后由你处理，其他人不能再认领',
      run: () => void exec('claim', '认领', () => taskApi.claim(t.id), 'claimed'),
    });
  }
  if (t.can_start) {
    ops.push({ key: 'start', label: '开始处理', primary: ops.length === 0, run: () => void exec('start', '开始处理', () => taskApi.start(t.id), 'started') });
  }
  for (const p of t.plugin_actions ?? []) {
    ops.push({ key: p.action, label: p.label, primary: ops.length === 0, run: () => openAction(p.action, t.id, `任务 ${t.id}`) });
  }
  for (const o of t.actions ?? []) {
    switch (o.key) {
      case 'close':
        ops.push({ key: o.key, label: o.label, primary: ops.length === 0 && !o.disabled_reason, disabled: !!o.disabled_reason, tooltip: o.disabled_reason || undefined,
          run: () => confirm(o, '任务将以「已处理」完结。') });
        break;
      case 'no_response':
        ops.push({ key: o.key, label: o.label, disabled: !!o.disabled_reason, tooltip: o.disabled_reason || undefined, run: () => confirm(o, '任务将以「无需处理」完结。') });
        break;
      case 'snooze':
        ops.push({
          key: o.key,
          label: o.label,
          icon: <DownOutlined />,
          tooltip: '到期后重新提醒，期间仍可直接处理',
          menu: o.snooze_ms.map((ms) => ({ key: ms, label: `推迟 ${fmtDuration(ms)}` })),
          onMenu: (ms) => void act(o, { snooze_ms: ms }),
        });
        break;
      case 'escalate':
        ops.push({ key: o.key, label: o.label, tooltip: `升级到「${o.next_node_name}」`, run: () => setEscalate(o) });
        break;
      case 'return':
        ops.push({ key: o.key, label: o.label, danger: true, tooltip: `退回「${o.prev_node_name}」`, run: () => setBack(o) });
        break;
      case 'link':
        ops.push({ key: o.key, label: o.label, icon: <ExportOutlined />, run: () => window.open(o.url, '_blank', 'noopener') });
        break;
    }
  }

  if (t.can_transfer) {
    ops.push({ key: 'transfer', label: '转交', tooltip: '留在当前节点，交给另一个人处理', run: () => setTransfer({ open: true, release: false, to: '', reason: '' }) });
  }

  const fill = props.layout === 'card' ? ({ flex: '1 1 0', minWidth: 0 } as const) : undefined;
  const button = (op: Op) => {
    const b = (
      <Button
        key={op.key}
        style={fill}
        type={op.primary ? 'primary' : 'default'}
        danger={op.danger}
        loading={busy === op.key}
        disabled={op.disabled || (!!busy && busy !== op.key)}
        onClick={op.run}
      >
        <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{op.label}</span>
        {op.menu && op.icon}
        {!op.menu && op.key === 'link' && op.icon}
      </Button>
    );
    const wrapped = op.menu ? (
      <Dropdown key={op.key} trigger={['click']} menu={{ items: op.menu, onClick: ({ key }) => op.onMenu?.(key) }}>
        {b}
      </Dropdown>
    ) : (
      b
    );
    return op.tooltip ? (
      <Tooltip key={op.key} title={op.tooltip}>
        {wrapped}
      </Tooltip>
    ) : (
      wrapped
    );
  };

  const limit = props.layout === 'card' ? (props.inline ?? 3) : ops.length;
  const shown = ops.slice(0, limit);
  const more = ops.slice(limit);
  const moreItems: MenuProps['items'] = more.map((op) =>
    op.menu
      ? { key: op.key, label: op.label, children: op.menu.map((m) => ({ ...m!, key: `${op.key}:${String(m!.key)}` })) }
      : { key: op.key, label: op.disabled && op.tooltip ? <Tooltip title={op.tooltip}>{op.label}</Tooltip> : op.label, disabled: op.disabled },
  );

  return (
    <>
      <div style={{ display: 'flex', gap: 8, flexWrap: props.layout === 'card' ? 'nowrap' : 'wrap' }}>
        {props.extra}
        {shown.map(button)}
        {more.length > 0 && (
          <Dropdown
            trigger={['click']}
            menu={{
              items: moreItems,
              onClick: ({ key }) => {
                const [opKey, sub] = String(key).split(':');
                const op = more.find((x) => x.key === opKey);
                if (sub) op?.onMenu?.(sub);
                else op?.run?.();
              },
            }}
          >
            <Button icon={<MoreOutlined />} aria-label="更多操作" />
          </Dropdown>
        )}
      </div>
      <Modal
        title={escalate ? `升级到「${escalate.next_node_name}」` : ''}
        open={!!escalate}
        okText="升级"
        cancelText="取消"
        confirmLoading={busy === 'escalate'}
        onCancel={() => setEscalate(undefined)}
        onOk={async () => {
          if (escalate && (await act(escalate, { note }))) {
            setEscalate(undefined);
            setNote('');
          }
        }}
        destroyOnClose
      >
        <p>任务将交给下一个节点处理，你仍然可以查看，但不能再处理。</p>
        <Input.TextArea rows={3} placeholder="备注（选填），如已尝试的处理" value={note} onChange={(e) => setNote(e.target.value)} />
      </Modal>
      <Modal
        title={back ? `退回「${back.prev_node_name}」` : ''}
        open={!!back}
        okText="退回"
        okButtonProps={{ danger: true, disabled: !note.trim() }}
        cancelText="取消"
        confirmLoading={busy === 'return'}
        onCancel={() => setBack(undefined)}
        onOk={async () => {
          if (back && (await act(back, { note: note.trim() }))) {
            setBack(undefined);
            setNote('');
          }
        }}
        destroyOnClose
      >
        <p>任务回到上一个节点，交给那里上次处理的人，并私聊通知他。你仍然可以查看，但不能再处理。</p>
        <Input.TextArea aria-label="退回原因" rows={3} placeholder="退回原因（必填），如缺少哪些资料" value={note} onChange={(e) => setNote(e.target.value)} />
      </Modal>
      <Modal
        title="转交"
        open={transfer.open}
        okText={transfer.release ? '放回待认领' : '转交'}
        cancelText="取消"
        okButtonProps={{ disabled: !transfer.reason.trim() || (!transfer.release && !/^[^\s@]+@[^\s@]+$/.test(transfer.to.trim())) }}
        confirmLoading={busy === 'transfer'}
        onCancel={() => setTransfer((s) => ({ ...s, open: false }))}
        onOk={async () => {
          const ok = await exec(
            'transfer',
            transfer.release ? '放回待认领' : '转交',
            () => taskApi.transfer({ id: t.id, assignee_id: transfer.release ? '' : transfer.to.trim(), reason: transfer.reason.trim(), expect_node: t.node_id }),
            'transferred',
          );
          if (ok) setTransfer((s) => ({ ...s, open: false }));
        }}
        destroyOnClose
      >
        <p style={{ color: 'rgba(0,0,0,0.55)' }}>任务留在「{t.card?.node_name || t.node_id}」，转交后你仍然可以查看，但不能再处理。</p>
        <Form layout="vertical">
          {t.claim_node && (
            <Form.Item style={{ marginBottom: 12 }}>
              <Radio.Group
                optionType="button"
                value={transfer.release}
                onChange={(e) => setTransfer((s) => ({ ...s, release: e.target.value }))}
                options={[
                  { value: false, label: '交给某人' },
                  { value: true, label: '放回待认领' },
                ]}
              />
            </Form.Item>
          )}
          {transfer.release ? (
            <p>任务回到待认领，重新通知到群，由其他人认领。</p>
          ) : (
            <Form.Item label="新处理人" required style={{ marginBottom: 12 }}>
              <Input placeholder="email，如 reviewer.erin@example.com" value={transfer.to} onChange={(e) => setTransfer((s) => ({ ...s, to: e.target.value }))} />
            </Form.Item>
          )}
          <Form.Item label="原因" required style={{ marginBottom: 0 }}>
            <Input.TextArea rows={3} placeholder="如：休假、不熟悉这类工单" value={transfer.reason} onChange={(e) => setTransfer((s) => ({ ...s, reason: e.target.value }))} />
          </Form.Item>
        </Form>
      </Modal>
    </>
  );
}
