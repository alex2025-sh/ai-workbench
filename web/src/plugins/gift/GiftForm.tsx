// 礼物申请表单。字段对应 VipOps 的 New Gift Distribution：
// Job Name、Distribution Type、Gift Set、Expire Type、Distribute Logic、Distribution Date、User Id、Remark，另加站点（决定套组列表）。
// RM 填写、RM 修改重提、COE 审批时修改用的是同一个表单。
import { useQuery } from '@tanstack/react-query';
import { DatePicker, Form, Input, InputNumber, Radio, Select, Tag, Tooltip, type FormInstance } from 'antd';
import dayjs, { type Dayjs } from 'dayjs';
import type { ObjectRef, PluginServices } from '../../plugin-sdk';

/** 单据里保存的表单，与 plugins/gift/gift.go 的 fields 一致。时间是毫秒，UID 是字符串。 */
export interface GiftData {
  job_name: string;
  site_id: string;
  gift_set_id: string;
  gift_set_name: string;
  distribute_logic: string;
  user_ids: string[];
  distribution_date: number;
  expire_type: 1 | 2;
  expire_at?: number;
  expire_days?: number;
  remark: string;
}

/** 界面上的值。 */
export interface FormValues {
  job_name?: string;
  site_id?: string;
  gift_set_id?: string;
  distribute_logic?: string;
  user_ids?: string;
  distribution_date?: Dayjs;
  expire_type?: 1 | 2;
  expire_at?: Dayjs;
  expire_days?: number;
  remark?: string;
}

export const toValues = (d: GiftData): FormValues => ({
  ...d,
  user_ids: d.user_ids.join('\n'),
  distribution_date: dayjs(d.distribution_date),
  expire_at: d.expire_at ? dayjs(d.expire_at) : undefined,
});

/** 提交内容。校验与规整以服务端为准，这里只转换类型。 */
export const toInput = (v: FormValues) => ({
  job_name: v.job_name,
  site_id: v.site_id,
  gift_set_id: v.gift_set_id,
  distribute_logic: v.distribute_logic,
  user_ids: splitUids(v.user_ids),
  distribution_date: v.distribution_date?.valueOf(),
  expire_type: v.expire_type,
  ...(v.expire_type === 1 ? { expire_at: v.expire_at?.valueOf() } : { expire_days: v.expire_days }),
  remark: v.remark,
});

const splitUids = (s = '') => s.split(/[\s,，;]+/).filter(Boolean);

interface Options {
  sites: string[];
  logics: { value: string; label: string }[];
  gift_sets: { id: string; name: string }[];
}

export function GiftForm(props: {
  form: FormInstance<FormValues>;
  initial: FormValues;
  /** 由任务绑定、谁都不能改的参数。 */
  locked: string[];
  services: PluginServices;
  object?: ObjectRef;
  disabled?: boolean;
}) {
  const { form, locked } = props;
  const site = Form.useWatch('site_id', form) ?? props.initial.site_id;
  const expireType = Form.useWatch('expire_type', form) ?? props.initial.expire_type;
  const options = useQuery({
    queryKey: ['gift', 'options', site ?? ''],
    queryFn: () => props.services.read<Options>('gift.options', { site_id: site ?? '' }, props.object),
    staleTime: 60_000,
  });
  const lock = (name: string) => locked.includes(name);
  const label = (name: string, text: string) =>
    lock(name) ? (
      <span>
        {text}{' '}
        <Tooltip title="由任务带入，不能修改">
          <Tag style={{ marginInlineStart: 4 }}>来自任务</Tag>
        </Tooltip>
      </span>
    ) : (
      text
    );

  // 只读参数要能看清内容，不用默认的浅灰
  const readonly = (name: string) => (lock(name) ? { color: 'rgba(0,0,0,0.75)' } : undefined);

  return (
    <Form form={form} layout="vertical" initialValues={props.initial} disabled={props.disabled} requiredMark>
      <Form.Item name="job_name" label={label('job_name', '任务名称')} rules={[{ required: true, whitespace: true, message: '请填写任务名称' }]}>
        <Input maxLength={100} disabled={lock('job_name')} style={readonly('job_name')} />
      </Form.Item>
      <Form.Item label="发放类型" required tooltip="建单接口目前只接收 manual">
        <Radio.Group value="manual" options={[{ value: 'auto', label: 'auto', disabled: true }, { value: 'manual', label: 'manual' }]} />
      </Form.Item>
      <Form.Item name="site_id" label={label('site_id', '站点')} rules={[{ required: true, message: '请选择站点' }]}>
        <Select placeholder="请选择" disabled={lock('site_id')} options={(options.data?.sites ?? []).map((s) => ({ value: s, label: s }))}
          onChange={() => form.setFieldValue('gift_set_id', undefined)} />
      </Form.Item>
      <Form.Item name="gift_set_id" label="礼物套组" rules={[{ required: true, message: '请选择礼物套组' }]}
        validateStatus={options.isError ? 'error' : undefined} help={options.isError ? `套组加载失败：${options.error.message}` : undefined}>
        <Select showSearch optionFilterProp="label" placeholder={site ? '请选择' : '请先选择站点'} disabled={!site} loading={options.isFetching}
          options={(options.data?.gift_sets ?? []).map((g) => ({ value: g.id, label: `${g.name}（${g.id}）` }))} />
      </Form.Item>
      <Form.Item name="expire_type" label="过期方式" rules={[{ required: true, message: '请选择过期方式' }]}>
        <Select placeholder="请选择" options={[{ value: 2, label: '发放后若干天过期' }, { value: 1, label: '固定时间过期' }]} />
      </Form.Item>
      {expireType === 2 && (
        <Form.Item name="expire_days" label="有效天数" rules={[{ required: true, message: '请填写有效天数' }]}>
          <InputNumber min={1} max={3650} precision={0} addonAfter="天" style={{ width: 160 }} />
        </Form.Item>
      )}
      {expireType === 1 && (
        <Form.Item name="expire_at" label="过期时间" dependencies={['distribution_date']}
          rules={[{ required: true, message: '请选择过期时间' }, ({ getFieldValue }) => ({
            validator: (_, v?: Dayjs) => (!v || !getFieldValue('distribution_date') || v.isAfter(getFieldValue('distribution_date')) ? Promise.resolve() : Promise.reject(new Error('过期时间必须晚于计划发放时间'))),
          })]}>
          <DatePicker showTime style={{ width: 240 }} />
        </Form.Item>
      )}
      <Form.Item name="distribute_logic" label={label('distribute_logic', '发放逻辑')} tooltip="Distribute Logic" rules={[{ required: true, message: '请选择发放逻辑' }]}>
        <Select placeholder="请选择" disabled={lock('distribute_logic')} options={options.data?.logics ?? []} />
      </Form.Item>
      <Form.Item name="distribution_date" label="计划发放时间" rules={[{ required: true, message: '请选择计划发放时间' }, {
        validator: (_, v?: Dayjs) => (!v || v.isAfter(dayjs()) ? Promise.resolve() : Promise.reject(new Error('计划发放时间已过，请重新选择'))),
      }]}>
        <DatePicker showTime style={{ width: 240 }} />
      </Form.Item>
      <Form.Item name="user_ids" required label={label('user_ids', '用户 UID')} extra={lock('user_ids') ? undefined : '1–10 个，用逗号或换行分隔'}
        rules={[{ validator: (_, v?: string) => {
          const ids = splitUids(v);
          if (ids.length === 0 || ids.length > 10) return Promise.reject(new Error('请填写 1–10 个 UID'));
          return ids.every((x) => /^[1-9]\d*$/.test(x)) ? Promise.resolve() : Promise.reject(new Error('UID 只能是数字'));
        } }]}>
        <Input.TextArea autoSize={{ minRows: 1, maxRows: 6 }} disabled={lock('user_ids')} style={readonly('user_ids')} />
      </Form.Item>
      <Form.Item name="remark" label={label('remark', '申请原因')} rules={[{ required: true, whitespace: true, message: '请填写申请原因' }]}>
        <Input.TextArea autoSize={{ minRows: 2, maxRows: 6 }} maxLength={500} disabled={lock('remark')} />
      </Form.Item>
    </Form>
  );
}
