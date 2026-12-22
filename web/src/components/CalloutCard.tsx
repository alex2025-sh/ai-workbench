// 审批通过后外部调用（如 VipOps 建单）的状态：执行中、成功的单号、失败原因与重试。
import { Alert, App as AntApp, Button, Card, Popconfirm, Space, Tag, Typography } from 'antd';
import { useEffect, useState } from 'react';
import { taskApi } from '../api/services';
import type { CalloutResult } from '../api/types';

export function CalloutCard({ taskId, result: r, onChanged }: { taskId: string; result: CalloutResult; onChanged: () => void }) {
  const { message } = AntApp.useApp();
  const [busy, setBusy] = useState(false);
  // 建单在后台进行，通常几秒内完成；没有结果时继续刷新
  useEffect(() => {
    if (r.status !== 'pending') return;
    const t = setTimeout(onChanged, 5_000);
    return () => clearTimeout(t);
  });

  const retry = async () => {
    setBusy(true);
    try {
      await taskApi.retryCallout(taskId);
      message.success('已重新提交');
    } catch (e) {
      message.error((e as Error).message);
    } finally {
      setBusy(false);
      onChanged();
    }
  };

  return (
    <Card size="small" title={r.label}>
      {r.status === 'succeeded' && (
        <Space>
          <Tag color="success" style={{ marginInlineEnd: 0 }}>成功</Tag>
          <Typography.Text copyable={{ text: r.external_id }}>{r.external_id}</Typography.Text>
        </Space>
      )}
      {r.status === 'pending' && (
        <Space direction="vertical" size={4}>
          <Tag color="processing">进行中</Tag>
          <Typography.Text type="secondary">失败会自动重试，不需要操作。</Typography.Text>
        </Space>
      )}
      {r.status === 'failed' && (
        <Space direction="vertical" size={12} style={{ width: '100%' }}>
          <Alert
            type="error"
            showIcon
            message={r.uncertain ? '失败：没有得到对方的结果' : '失败：对方拒绝'}
            description={
              <>
                <div>{r.error}</div>
                <div style={{ marginTop: 4 }}>{r.uncertain ? '对方可能已经建单。重试是安全的；重新申请前，请先到对方系统核对。' : '内容有错时，请申请人从来源任务重新申请。'}</div>
              </>
            }
          />
          {r.can_retry && (
            <Popconfirm title="按原内容重试？" okText="重试" cancelText="取消" onConfirm={retry}>
              <Button loading={busy}>重试</Button>
            </Popconfirm>
          )}
        </Space>
      )}
    </Card>
  );
}
