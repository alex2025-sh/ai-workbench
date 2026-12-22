// 礼物申请插件（gift.application）。内容全部来自 launch.input，按 mode 显示：
//   create   RM 从信号任务发起；review   RM 核对 AI 创建的、推送来的或被驳回的申请；approve   COE 审批（只读）。
import { Alert, App as AntApp, Button, DatePicker, Descriptions, Form, Input, Select, Space } from 'antd';
import dayjs, { type Dayjs } from 'dayjs';
import timezone from 'dayjs/plugin/timezone';
import utc from 'dayjs/plugin/utc';
import { useState } from 'react';
import { ApiError, encodeJson } from '../../api/client';
import { giftApi } from '../../api/services';
import type { PluginProps } from '../host';

dayjs.extend(utc);
dayjs.extend(timezone);

// 时间一律按北京时间填写和显示，与任务详情、Lark 卡片一致，不随浏览器所在时区变化。
const TZ = 'Asia/Shanghai';
const WALL = 'YYYY-MM-DD HH:mm';
const toWall = (v: string) => dayjs(/^\d+$/.test(v) ? (Number(v) < 1e11 ? Number(v) * 1000 : Number(v)) : v).tz(TZ).format(WALL);
const fromWall = (d: Dayjs) => String(dayjs.tz(d.format(WALL), TZ).valueOf());

const logics = [
  { value: 'birthday', label: 'Birthday Gift' },
  { value: 'upgrade', label: 'Upgrade Gift' },
  { value: 'welcome', label: 'Welcome Gift' },
];

interface Values {
  uid: string;
  site_id: string;
  distribute_logic?: string;
  gift_set: string;
  distribution_date?: Dayjs;
  remark: string;
}

const intro: Record<string, string> = {
  create: '提交后会创建一个礼物申请并交给 COE，当前任务保持不变。',
  review: '请核对内容，确认后提交给 COE。提交后不能撤回。',
  approve: '通过后自动在 VipOps 建单，不能撤销；驳回会退回给申请人修改。',
};

export default function GiftApplication({ launch, task, emit, done }: PluginProps) {
  const { message } = AntApp.useApp();
  const [form] = Form.useForm<Values>();
  const [note, setNote] = useState('');
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState<string>();
  const mode = String(launch.input.mode);
  const v = (k: string) => String(launch.input[k] ?? '');
  const required = (label: string) => [{ required: true, message: `请填写${label}` }];

  const run = async (action: string, label: string, call: () => Promise<{ id: string }>, data: object) => {
    setBusy(action);
    setError(undefined);
    try {
      const r = await call();
      message.success(`${label}成功`);
      emit('submitted', { ...launch.input, ...data, action, task_id: r.id, source_task_id: task.id });
      done();
    } catch (e) {
      setError(e instanceof ApiError && e.code === 'Aborted' ? '内容已经变化，请关闭后重新打开' : (e as Error).message);
    } finally {
      setBusy(undefined);
    }
  };

  const submit = async () => {
    const x = await form.validateFields().catch(() => undefined);
    if (!x) return;
    const fields = { ...x, distribution_date: fromWall(x.distribution_date!) };
    await run('submit', '提交', () => giftApi.submit({ task_id: task.id, fields_json: encodeJson(fields), expect_version: task.version }), fields);
  };
  const review = (approve: boolean) => {
    if (!approve && !note.trim()) return setError('请填写驳回原因');
    void run(approve ? 'approve' : 'reject', approve ? '通过' : '驳回', () => giftApi.review({ task_id: task.id, approve, note: note.trim(), expect_version: task.version }), { note: note.trim() });
  };

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      {v('reject_note') ? <Alert type="warning" showIcon message="被驳回，请修改后重新提交" description={v('reject_note')} /> : <Alert type="info" message={intro[mode]} />}
      {task.by_ai && mode === 'review' && <Alert type="info" showIcon message="这个申请由 AI 创建，提交前请逐项核对" />}
      {mode === 'approve' ? (
        <>
          <Descriptions size="small" bordered column={1} labelStyle={{ width: 120 }}
            items={[
              { key: 'u', label: '用户 UID', children: v('uid') },
              { key: 'l', label: '发放逻辑', children: logics.find((l) => l.value === v('distribute_logic'))?.label ?? v('distribute_logic') },
              { key: 's', label: '站点', children: v('site_id') },
              { key: 'g', label: '礼物套组', children: v('gift_set') },
              { key: 'd', label: '计划发放时间', children: `${toWall(v('distribution_date'))}（北京时间）` },
              { key: 'r', label: '申请原因', children: v('remark') },
            ]} />
          <Input.TextArea aria-label="审批意见" placeholder="审批意见（驳回时必填）" rows={2} maxLength={300} value={note} onChange={(e) => setNote(e.target.value)} />
        </>
      ) : (
        <Form form={form} layout="vertical" requiredMark={false} style={{ marginBottom: -12 }}
          initialValues={{ uid: v('uid'), site_id: v('site_id'), gift_set: v('gift_set'), remark: v('remark'), distribute_logic: v('distribute_logic') || undefined, distribution_date: v('distribution_date') ? dayjs(toWall(v('distribution_date'))) : undefined }}>
          <Form.Item name="uid" label="用户 UID" rules={required('用户 UID')} style={{ marginBottom: 12 }}><Input /></Form.Item>
          <Form.Item name="distribute_logic" label="发放逻辑" rules={required('发放逻辑')} style={{ marginBottom: 12 }}><Select options={logics} placeholder="请选择" /></Form.Item>
          <Form.Item name="site_id" label="站点" rules={required('站点')} style={{ marginBottom: 12 }}><Input /></Form.Item>
          <Form.Item name="gift_set" label="礼物套组" rules={required('礼物套组')} style={{ marginBottom: 12 }}><Input /></Form.Item>
          <Form.Item name="distribution_date" label="计划发放时间（北京时间）" rules={required('计划发放时间')} style={{ marginBottom: 12 }}><DatePicker showTime={{ format: 'HH:mm' }} format={WALL} style={{ width: '100%' }} /></Form.Item>
          <Form.Item name="remark" label="申请原因" rules={required('申请原因')} style={{ marginBottom: 12 }}><Input.TextArea rows={3} maxLength={300} /></Form.Item>
        </Form>
      )}
      {error && <Alert type="error" showIcon message={error} />}
      {mode === 'approve' ? (
        <Space>
          <Button type="primary" loading={busy === 'approve'} disabled={!!busy} onClick={() => review(true)}>通过</Button>
          <Button danger loading={busy === 'reject'} disabled={!!busy} onClick={() => review(false)}>驳回</Button>
        </Space>
      ) : (
        <Button type="primary" loading={!!busy} onClick={() => void submit()}>提交给 COE</Button>
      )}
    </Space>
  );
}
