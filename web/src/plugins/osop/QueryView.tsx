// OSOP 查询（模拟数据）：查询类插件的最小实现，只用 services.read。
import { useQuery } from '@tanstack/react-query';
import { Alert, Segmented, Space, Table, Typography } from 'antd';
import { useState } from 'react';
import type { PluginProps } from '../../plugin-sdk';

interface Result {
  uid: string;
  records: { id: string; kind: string; amount: string; status: string; at: string }[];
}

export default function QueryView({ taskId, services }: PluginProps) {
  const [kind, setKind] = useState('');
  const q = useQuery({ queryKey: ['osop', taskId, kind], queryFn: () => services.read<Result>('osop.orders', { kind }) });
  return (
    <Space direction="vertical" size={12} style={{ width: '100%' }}>
      <Typography.Text type="secondary">客户 {q.data?.uid ?? '…'} · 模拟数据</Typography.Text>
      <Segmented value={kind} onChange={setKind} options={[{ value: '', label: '全部' }, { value: '提现', label: '提现' }, { value: '充值', label: '充值' }]} />
      {q.error && <Alert type="error" showIcon message={q.error.message} />}
      <Table size="small" rowKey="id" loading={q.isFetching} pagination={false} dataSource={q.data?.records}
        columns={[{ title: '类型', dataIndex: 'kind' }, { title: '金额', dataIndex: 'amount' }, { title: '状态', dataIndex: 'status' }, { title: '时间', dataIndex: 'at' }]} />
    </Space>
  );
}
