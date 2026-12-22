// 礼物申请的唯一界面：新建、查看、修改重提、审批都在这里。
// 显示什么只看服务端返回的单据（phase、allowedActions），不按角色或动作名判断，所以新增角色不用改这里。
import { useQuery } from '@tanstack/react-query';
import { Alert, App as AntApp, Button, Descriptions, Form, Input, Popconfirm, Space, Spin, Table, Tag, Timeline, Typography } from 'antd';
import dayjs from 'dayjs';
import { useState } from 'react';
import { isOpen, useIdemKey, useInvoke, useObject, type BoundField, type ObjectRef, type ObjectView, type Phase, type PluginProps, type PluginServices } from '../../plugin-sdk';
import { GiftForm, toInput, toValues, type FormValues, type GiftData } from './GiftForm';

interface Data {
  form: GiftData;
  locked?: string[];
  note?: string;
  result?: { job_id: string; users: { uid: string; status: 'pending' | 'done' | 'failed'; reason?: string }[] };
}

const phaseColor: Record<Phase, string> = { IN_PROGRESS: 'processing', REJECTED: 'error', SUCCEEDED: 'success', PARTIAL: 'warning', FAILED: 'error', CANCELED: 'default' };
const fmt = (ms?: number | string) => (ms ? dayjs(Number(ms)).format('YYYY-MM-DD HH:mm:ss') : '—');
const logicLabel: Record<string, string> = { birthday: 'Birthday Gift', upgrade: 'Upgrade Gift', welcome: 'Welcome Gift' };
const fieldNames: Record<string, string> = { job_name: '任务名称', site_id: '站点', gift_set_id: '礼物套组', distribute_logic: '发放逻辑', user_ids: '用户 UID', distribution_date: '计划发放时间', expire_type: '过期方式', expire_at: '过期时间', expire_days: '有效天数', remark: '申请原因' };

export default function RequestView({ action, taskId, object, visible, services }: PluginProps) {
  const [ref, setRef] = useState<ObjectRef | undefined>(object);
  const [again, setAgain] = useState(false);
  const open = useQuery({ queryKey: ['plugin', 'open', 'gift', taskId], queryFn: () => services.open<Data>(action!), enabled: !object && !!action, staleTime: 0, refetchOnWindowFocus: false });
  const current = ref ?? open.data?.object?.ref;
  const obj = useObject<Data>(services, current, visible);

  if (!object && open.isPending) return <Spin style={{ display: 'block', margin: 48 }} />;
  if (open.error && !ref) return <Alert type="error" showIcon message="打不开这个动作" description={open.error.message} />;
  if (!current || again) {
    return <NewRequest bound={open.data?.bound ?? []} services={services} onDone={(r) => { setRef(r); setAgain(false); }} />;
  }
  if (obj.error && !obj.data) return <Alert type="error" showIcon message="加载失败" description={obj.error.message} />;
  if (!obj.data) return <Spin style={{ display: 'block', margin: 48 }} />;
  const canApplyAgain = action === 'gift.submit' && !isOpen(obj.data.phase);
  return <Request key={obj.data.revision + obj.data.status} obj={obj.data} services={services} onAgain={canApplyAgain ? () => { setAgain(true); void open.refetch(); } : undefined} />;
}

function NewRequest({ bound, services, onDone }: { bound: BoundField[]; services: PluginServices; onDone: (ref: ObjectRef) => void }) {
  const { message } = AntApp.useApp();
  const [form] = Form.useForm<FormValues>();
  const [error, setError] = useState<string>();
  const invoke = useInvoke<Data>(services);
  const idem = useIdemKey();
  const initial: FormValues = {
    expire_type: 2,
    expire_days: 30,
    distribution_date: dayjs().add(1, 'hour').startOf('minute'),
    ...Object.fromEntries(bound.map((b) => [b.name, b.display])),
  };
  const submit = async () => {
    const v = await form.validateFields().catch(() => undefined);
    if (!v) return;
    setError(undefined);
    const input = { form: toInput(v) };
    try {
      const r = await invoke.mutateAsync({ action: 'gift.submit', args: { input, idemKey: idem.of(input) } });
      if (r.result === 'REJECTED') return setError(r.message);
      idem.reset();
      message.success('已提交，等待 COE 审批');
      onDone(r.object.ref);
    } catch (e) {
      setError((e as Error).message); // 结果未知时再点一次用的是同一个幂等键，不会重复提交
    }
  };
  return (
    <>
      <GiftForm form={form} initial={initial} locked={bound.filter((b) => !b.editable).map((b) => b.name)} services={services} />
      {error && <Alert type="error" showIcon message={error} style={{ marginBottom: 12 }} />}
      <Button type="primary" block loading={invoke.isPending} onClick={() => void submit()}>提交审批</Button>
    </>
  );
}

function Request({ obj, services, onAgain }: { obj: ObjectView<Data>; services: PluginServices; onAgain?: () => void }) {
  const { message } = AntApp.useApp();
  const [form] = Form.useForm<FormValues>();
  const [note, setNote] = useState('');
  const [error, setError] = useState<string>();
  const invoke = useInvoke<Data>(services);
  const idem = useIdemKey();
  const can = (a: string) => obj.allowedActions.includes(a);
  const editable = can('gift.approve') || can('gift.resubmit');
  const d = obj.data;
  const initial = toValues(d.form);
  const values = Form.useWatch([], form) as FormValues | undefined;
  const changed = editable && values ? diff(toInput(initial), toInput({ ...initial, ...values })) : [];

  const run = async (action: string, done: string, withForm: boolean) => {
    let input: Record<string, unknown> = { note: note.trim() };
    if (withForm) {
      const v = await form.validateFields().catch(() => undefined);
      if (!v) return;
      input = { ...input, form: toInput({ ...initial, ...v }) };
    }
    if (action === 'gift.reject' && !note.trim()) return setError('请先在审批意见里写明驳回原因');
    setError(undefined);
    try {
      const r = await invoke.mutateAsync({ action, args: { input, idemKey: idem.of({ action, rev: obj.revision, input }), object: obj.ref, expectRevision: obj.revision } });
      if (r.result === 'REJECTED') return setError(r.message);
      idem.reset();
      message.success(done);
    } catch (e) {
      setError((e as Error).message);
    }
  };

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <div>
        <Space wrap>
          <Tag color={phaseColor[obj.phase]} data-testid="status">{obj.statusLabel}</Tag>
          <Typography.Text type="secondary" copyable={{ text: obj.ref.id }}>{obj.ref.id}</Typography.Text>
        </Space>
        <div><Typography.Text type="secondary">申请人 {obj.ownerId}{obj.externalId && ` · VipOps 任务 ${obj.externalId}`}</Typography.Text></div>
      </div>
      {obj.status === 'rejected' && d.note && <Alert type="warning" showIcon message="驳回原因" description={d.note} />}
      {obj.status === 'dispatch_rejected' && <Alert type="error" showIcon message="VipOps 拒绝建单" description={`${obj.lastError}。COE 修改后可以用原单号重新提交。`} />}
      {obj.status !== 'dispatch_rejected' && obj.lastError && <Alert type="info" showIcon message={obj.lastError} />}

      {obj.similar.length > 0 && (
        <Alert type="warning" showIcon message="可能重复：12 个月内有相同客户、相同发放逻辑的申请"
          description={
            <ul style={{ margin: 0, paddingInlineStart: 18 }}>
              {obj.similar.map((s) => (
                <li key={s.id}>{s.matched.join('、')} — {s.id}（{s.statusLabel}，{s.ownerId}，{fmt(s.createdAt)}）</li>
              ))}
            </ul>
          } />
      )}

      {d.result && (
        <Table size="small" pagination={false} rowKey="uid" dataSource={d.result.users}
          columns={[
            { title: '用户 UID', dataIndex: 'uid' },
            { title: '发放结果', dataIndex: 'status', render: (s: string) => ({ pending: <Tag>待发放</Tag>, done: <Tag color="success">已发放</Tag>, failed: <Tag color="error">失败</Tag> })[s] },
            { title: '说明', dataIndex: 'reason', render: (r?: string) => r || '—' },
          ]} />
      )}

      {editable ? (
        <GiftForm form={form} initial={initial} locked={d.locked ?? []} services={services} object={obj.ref} disabled={invoke.isPending} />
      ) : (
        <Descriptions size="small" column={1} bordered labelStyle={{ width: 120 }}
          items={[
            { key: 'n', label: '任务名称', children: d.form.job_name },
            { key: 's', label: '站点', children: d.form.site_id },
            { key: 'g', label: '礼物套组', children: `${d.form.gift_set_name}（${d.form.gift_set_id}）` },
            { key: 'l', label: '发放逻辑', children: logicLabel[d.form.distribute_logic] ?? d.form.distribute_logic },
            { key: 'u', label: '用户 UID', children: d.form.user_ids.join('、') },
            { key: 'd', label: '计划发放时间', children: fmt(d.form.distribution_date) },
            { key: 'e', label: '过期', children: d.form.expire_type === 2 ? `发放后 ${d.form.expire_days} 天` : fmt(d.form.expire_at) },
            { key: 'r', label: '申请原因', children: d.form.remark },
          ]} />
      )}

      {can('gift.approve') && (
        <div>
          {changed.length > 0 && <Alert type="info" showIcon style={{ marginBottom: 12 }} message={`你修改了：${changed.join('、')}`} description="通过后按修改后的内容建单，并通知申请人。" />}
          <Input.TextArea aria-label="审批意见" placeholder="审批意见（驳回时必填）" rows={2} maxLength={300} value={note} onChange={(e) => setNote(e.target.value)} />
        </div>
      )}
      {error && <Alert type="error" showIcon message={error} />}
      <Space wrap>
        {can('gift.approve') && (
          <Popconfirm title="确认通过？" description="通过后立即在 VipOps 建单，不能取消。" okText="通过" cancelText="再看看" onConfirm={() => run('gift.approve', '已通过，正在建单', true)}>
            <Button type="primary" loading={invoke.isPending}>{changed.length > 0 ? '按修改后的内容通过' : '通过'}</Button>
          </Popconfirm>
        )}
        {can('gift.reject') && <Button danger disabled={invoke.isPending} onClick={() => void run('gift.reject', '已驳回，申请回到发起它的任务', false)}>驳回</Button>}
        {can('gift.resubmit') && <Button type="primary" loading={invoke.isPending} onClick={() => void run('gift.resubmit', '已重新提交，等待 COE 审批', true)}>重新提交</Button>}
        {can('gift.withdraw') && (
          <Popconfirm title="确认撤回这张申请？" okText="撤回" cancelText="不撤回" onConfirm={() => run('gift.withdraw', '已撤回', false)}>
            <Button disabled={invoke.isPending}>撤回</Button>
          </Popconfirm>
        )}
        {onAgain && <Button onClick={onAgain}>再申请一份</Button>}
      </Space>

      <div>
        <Typography.Title level={5}>进展</Typography.Title>
        <Timeline
          items={obj.history.map((h) => ({
            children: (
              <div>
                <div>{h.label}{h.note && `：${h.note}`}</div>
                <Typography.Text type="secondary" style={{ fontSize: 12 }}>{fmt(h.at)} · {h.actor === 'system' ? '系统' : h.actor}</Typography.Text>
              </div>
            ),
          }))} />
      </div>
    </Space>
  );
}

function diff(a: object, b: object): string[] {
  const x = a as Record<string, unknown>;
  const y = b as Record<string, unknown>;
  return Object.keys(fieldNames).filter((k) => JSON.stringify(x[k]) !== JSON.stringify(y[k])).map((k) => fieldNames[k]);
}
