// 礼物申请插件（gift.application）。三种 mode：
//   create   RM 在来源任务上发起申请，提交后直接到 COE；
//   review   RM 核对 AI 代建的、推送来的或被驳回的申请，可以修改、提交或撤回；
//   approve  COE 审批：通过或驳回，内容只读。
// 能点哪些按钮只看服务端返回的 form.actions，mode 只决定文案。
import { Alert, App as AntApp, Button, DatePicker, Descriptions, Form, Input, Popconfirm, Select, Space, Spin } from 'antd';
import dayjs, { type Dayjs } from 'dayjs';
import timezone from 'dayjs/plugin/timezone';
import utc from 'dayjs/plugin/utc';
import { useEffect, useState } from 'react';
import { ApiError, encodeJson } from '../../api/client';
import { taskApi } from '../../api/services';
import type { FormField, TaskForm } from '../../api/types';
import type { PluginProps } from '../host';

const intro: Record<string, string> = {
  create: '提交后会创建一个礼物申请任务并交给 COE，当前任务保持不变。',
  review: '请核对内容，确认后提交给 COE。',
  approve: '通过后申请任务就结束了；驳回会退回给申请人修改。',
};

dayjs.extend(utc);
dayjs.extend(timezone);

// 时间一律按北京时间填写和显示，与任务详情、Lark 卡片一致，不随浏览器所在时区变化。
const TZ = 'Asia/Shanghai';
const WALL = 'YYYY-MM-DD HH:mm';
const toWall = (v: string) => dayjs(/^\d+$/.test(v) ? (Number(v) < 1e11 ? Number(v) * 1000 : Number(v)) : v).tz(TZ).format(WALL);
const fromWall = (d: Dayjs) => String(dayjs.tz(d.format(WALL), TZ).valueOf());

function show(f: FormField): string {
  if (!f.value) return '—';
  if (f.type === 'enum') return f.options.find((o) => o.value === f.value)?.label ?? f.value;
  if (f.type === 'datetime') return toWall(f.value);
  return f.value;
}

export default function GiftApplication({ launch, task, emit, done }: PluginProps) {
  const { message } = AntApp.useApp();
  const [form] = Form.useForm<Record<string, string | Dayjs | undefined>>();
  const [data, setData] = useState<TaskForm>();
  const [note, setNote] = useState('');
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState<string>();
  const mode = String(launch.input?.mode ?? 'review');

  useEffect(() => {
    taskApi.form(task.id).then(setData, (e: Error) => setError(e.message));
  }, [task.id]);

  if (!data) return error ? <Alert type="error" showIcon message="打开失败" description={error} /> : <Spin style={{ display: 'block', margin: 48 }} />;
  const can = (a: string) => data.actions.includes(a);
  const editable = can('create_task') || can('submit');

  const run = async (action: string, label: string) => {
    let fields: Record<string, string> | undefined;
    if (action === 'create_task' || action === 'submit') {
      const v = await form.validateFields().catch(() => undefined);
      if (!v) return;
      fields = Object.fromEntries(Object.entries(v).map(([k, x]) => [k, dayjs.isDayjs(x) ? fromWall(x) : (x ?? '')]));
    }
    if (action === 'reject' && !note.trim()) return setError('请填写驳回原因');
    setBusy(action);
    setError(undefined);
    try {
      const at = { id: task.id, expect_node: data.node_id };
      const r =
        action === 'create_task'
          ? await taskApi.createLinked({ ...at, fields_json: encodeJson(fields) })
          : await taskApi.act({ ...at, action, note: note.trim(), expect_version: data.version, fields_json: fields && encodeJson(fields) });
      message.success(`${label}成功`);
      emit('submitted', { action, task_id: r.id, source_task_id: task.id, note: note.trim(), ...(launch.input ?? {}), ...fields });
      done();
    } catch (e) {
      const stale = e instanceof ApiError && e.code === 'Aborted';
      setError(stale ? '内容已经变化，请关闭后重新打开' : (e as Error).message);
    } finally {
      setBusy(undefined);
    }
  };

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      {data.note ? <Alert type="warning" showIcon message="被驳回，请修改后重新提交" description={data.note} /> : <Alert type="info" message={intro[mode]} />}
      {task.by_ai && mode === 'review' && <Alert type="info" showIcon message="这个申请由 AI 创建，提交前请逐项核对" />}
      {editable ? (
        <Form form={form} layout="vertical" initialValues={Object.fromEntries(data.fields.map((f) => [f.name, f.type === 'datetime' ? (f.value ? dayjs(toWall(f.value)) : undefined) : f.value || undefined]))}>
          {data.fields.map((f) => (
            <Form.Item key={f.name} name={f.name} label={f.type === 'datetime' ? `${f.label}（北京时间）` : f.label} rules={[{ required: f.required, whitespace: f.type !== 'datetime', type: f.type === 'datetime' ? 'object' : 'string', message: `请填写${f.label}` }]} style={{ marginBottom: 12 }}>
              {f.type === 'enum' ? (
                <Select options={f.options} placeholder="请选择" />
              ) : f.type === 'datetime' ? (
                <DatePicker showTime={{ format: 'HH:mm' }} format={WALL} style={{ width: '100%' }} />
              ) : f.name === 'remark' ? (
                <Input.TextArea rows={3} maxLength={300} />
              ) : (
                <Input />
              )}
            </Form.Item>
          ))}
        </Form>
      ) : (
        <Descriptions size="small" bordered column={1} labelStyle={{ width: 120 }} items={data.fields.map((f) => ({ key: f.name, label: f.label, children: show(f) }))} />
      )}
      {can('reject') && <Input.TextArea aria-label="审批意见" placeholder="审批意见（驳回时必填）" rows={2} maxLength={300} value={note} onChange={(e) => setNote(e.target.value)} />}
      {error && <Alert type="error" showIcon message={error} />}
      <Space wrap>
        {can('create_task') && <Button type="primary" loading={busy === 'create_task'} onClick={() => void run('create_task', '提交')}>提交给 {data.next_assignee}</Button>}
        {can('submit') && <Button type="primary" loading={busy === 'submit'} onClick={() => void run('submit', '提交')}>提交给 {data.next_assignee}</Button>}
        {can('approve') && <Button type="primary" loading={busy === 'approve'} onClick={() => void run('approve', '通过')}>通过</Button>}
        {can('reject') && <Button danger loading={busy === 'reject'} onClick={() => void run('reject', '驳回')}>驳回</Button>}
        {can('withdraw') && (
          <Popconfirm title="不申请了？" description="申请任务会结束，之后可以重新发起。" okText="撤回" cancelText="取消" onConfirm={() => run('withdraw', '撤回')}>
            <Button loading={busy === 'withdraw'}>撤回</Button>
          </Popconfirm>
        )}
      </Space>
    </Space>
  );
}
