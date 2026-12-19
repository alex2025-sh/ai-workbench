// 任务关联的插件单据（如礼物申请），进行中时自动刷新。没有关联单据时不显示。
import { useQuery } from '@tanstack/react-query';
import { Button, Card, Space, Tag, Typography } from 'antd';
import { pluginApi } from '../api/plugins';
import { fmtTime, phaseColor } from '../format';
import { useHost } from '../plugin-host/PluginHost';

export function TaskObjects({ taskId }: { taskId: string }) {
  const { manifests, openObject } = useHost();
  const { data } = useQuery({
    queryKey: ['plugin', 'list', 'task', taskId],
    queryFn: () => pluginApi.objects({ scope: 'task', taskId }),
    refetchInterval: (q) => (q.state.data?.items.some((o) => o.phase === 'IN_PROGRESS') ? 5_000 : false),
  });
  if (!data?.items.length) return null;
  return (
    <Card size="small" title="关联申请">
      {data.items.map((o) => (
        <div key={o.ref.id} style={{ display: 'flex', justifyContent: 'space-between', gap: 8, padding: '4px 0' }}>
          <Space wrap size={4}>
            <Tag color={phaseColor[o.phase]}>{o.statusLabel}</Tag>
            <span>{manifests.find((m) => m.key === o.pluginKey)?.object?.name}</span>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>{fmtTime(o.createdAt)}</Typography.Text>
          </Space>
          <Button type="link" size="small" onClick={() => openObject(o.pluginKey, o.ref)}>查看</Button>
        </div>
      ))}
    </Card>
  );
}
