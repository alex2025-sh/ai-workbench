// 礼物申请在任务详情里的两块：VipOps 建单结果、关联任务。
import { Alert, Card, List, Space, Tag, Typography } from 'antd';
import { useEffect } from 'react';
import { Link } from 'react-router-dom';
import type { JobResult, LinkedTask } from '../api/types';
import { resolutionLabel, taskStatusColor, taskStatusLabel } from '../format';

const jobTag = { pending: { color: 'processing', text: '建单中' }, succeeded: { color: 'success', text: '已建单' }, failed: { color: 'error', text: '建单失败' } } as const;

function JobTag({ job }: { job: JobResult }) {
  const t = jobTag[job.status];
  return <Tag color={t.color} style={{ marginInlineEnd: 0 }}>{t.text}{job.id && ` ${job.id}`}</Tag>;
}

export function JobCard({ job, onRefresh }: { job: JobResult; onRefresh: () => void }) {
  // 建单在后台进行，通常几秒内完成；没有结果时继续刷新
  useEffect(() => {
    if (job.status !== 'pending') return;
    const t = setTimeout(onRefresh, 5_000);
    return () => clearTimeout(t);
  });
  return (
    <Card size="small" title="VipOps 建单">
      {job.status === 'failed' ? (
        <Alert
          type="error"
          showIcon
          message={job.uncertain ? '没有得到 VipOps 的结果' : 'VipOps 拒绝建单'}
          description={
            <>
              <div>{job.error}</div>
              <div style={{ marginTop: 4 }}>{job.uncertain ? '可能已经建单，重新申请前请先到 VipOps 核对。' : '请 RM 从来源任务修改内容后重新申请。'}</div>
            </>
          }
        />
      ) : (
        <Space direction="vertical" size={4}>
          <JobTag job={job} />
          {job.status === 'pending' && <Typography.Text type="secondary">失败会自动重试，不需要操作。</Typography.Text>}
        </Space>
      )}
    </Card>
  );
}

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
              <Space direction="vertical" size={4} style={{ width: '100%' }}>
                <Space wrap size={6}>
                  <Tag style={{ marginInlineEnd: 0 }}>{l.origin ? '来源' : '礼物申请'}</Tag>
                  {l.can_open ? <Link to={`/tasks/${l.id}`}>{l.title}</Link> : <Typography.Text>{l.title}</Typography.Text>}
                </Space>
                <Space wrap size={6}>
                  <Tag color={taskStatusColor[l.status]} style={{ marginInlineEnd: 0 }}>{solved ? resolutionLabel[l.resolution] ?? l.resolution : `${l.node_name} · ${taskStatusLabel[l.status]}`}</Tag>
                  {l.job && <JobTag job={l.job} />}
                  {!solved && l.assignee_id && <Typography.Text type="secondary" style={{ fontSize: 12 }}>{l.assignee_id}</Typography.Text>}
                </Space>
              </Space>
            </List.Item>
          );
        }}
      />
    </Card>
  );
}
