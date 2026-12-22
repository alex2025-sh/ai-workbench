// 关联任务：来源任务和从它发起的申请互相列出。没有权限打开的只显示标题与状态。
import { Card, List, Space, Tag, Typography } from 'antd';
import { Link } from 'react-router-dom';
import type { LinkedTask } from '../api/types';
import { resolutionLabel, taskStatusColor, taskStatusLabel } from '../format';

export function LinkedTasks({ items }: { items: LinkedTask[] }) {
  if (items.length === 0) return null;
  return (
    <Card size="small" title="关联任务">
      <List
        size="small"
        dataSource={items}
        renderItem={(l) => {
          const solved = l.status === 'TASK_STATUS_SOLVED';
          return (
            <List.Item style={{ paddingInline: 0 }}>
              <Space direction="vertical" size={2} style={{ width: '100%' }}>
                <Space wrap size={6}>
                  <Tag style={{ marginInlineEnd: 0 }}>{l.rel === 'origin' ? '来源' : '发起的'}</Tag>
                  {l.can_open ? <Link to={`/tasks/${l.id}`}>{l.title}</Link> : <Typography.Text>{l.title}</Typography.Text>}
                </Space>
                <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                  <Tag color={taskStatusColor[l.status]} style={{ marginInlineEnd: 6 }}>{solved ? resolutionLabel[l.resolution] ?? l.resolution : taskStatusLabel[l.status]}</Tag>
                  {l.task_type_name}
                  {!solved && ` · ${l.node_name}${l.assignee_id ? ` · ${l.assignee_id}` : ''}`}
                </Typography.Text>
              </Space>
            </List.Item>
          );
        }}
      />
    </Card>
  );
}
