// 我的申请 /requests：我提交的、我审批过的插件单据。所有插件共用，点一行在扩展区打开。
// /requests/:plugin/:id 是 Lark 通知里的深链，进入后直接打开那张单据。
import { useInfiniteQuery } from '@tanstack/react-query';
import { Alert, Button, Empty, Table, Tabs, Tag, Typography } from 'antd';
import { useEffect, useState } from 'react';
import { useParams } from 'react-router-dom';
import { pluginApi } from '../api/plugins';
import { useHost } from '../plugin-host/PluginHost';
import type { ObjectView } from '../plugin-sdk';
import { fmtTime, phaseColor } from '../format';

export default function Requests() {
  const { plugin, id } = useParams();
  const { manifests, openObject } = useHost();
  const [scope, setScope] = useState<'mine' | 'reviewed'>('mine');
  const q = useInfiniteQuery({
    queryKey: ['plugin', 'list', scope],
    queryFn: ({ pageParam }) => pluginApi.objects({ scope, cursor: pageParam }),
    initialPageParam: '',
    getNextPageParam: (p) => p.next || undefined,
    refetchInterval: (query) => (query.state.data?.pages.some((p) => p.items.some((o) => o.phase === 'IN_PROGRESS')) ? 10_000 : false),
  });
  const nameOf = (key: string) => manifests.find((m) => m.key === key)?.object?.name ?? key;

  useEffect(() => {
    const type = manifests.find((m) => m.key === plugin)?.object?.type;
    if (plugin && id && type) openObject(plugin, { type, id });
  }, [plugin, id, manifests, openObject]);

  return (
    <>
      <Tabs activeKey={scope} onChange={(k) => setScope(k as 'mine' | 'reviewed')} items={[{ key: 'mine', label: '我提交的' }, { key: 'reviewed', label: '我审批过的' }]} />
      {q.error && <Alert type="error" showIcon message={q.error.message} style={{ marginBottom: 12 }} />}
      <Table<ObjectView>
        size="small"
        rowKey={(o) => `${o.pluginKey}/${o.ref.id}`}
        loading={q.isPending}
        pagination={false}
        scroll={{ x: 'max-content' }}
        dataSource={q.data?.pages.flatMap((p) => p.items)}
        locale={{ emptyText: <Empty description={scope === 'mine' ? '还没有提交过申请。在任务上点插件按钮可以发起。' : '还没有审批过申请'} /> }}
        columns={[
          { title: '单号', render: (_, o) => <Button type="link" size="small" style={{ padding: 0 }} onClick={() => openObject(o.pluginKey, o.ref)}>{o.ref.id}</Button> },
          { title: '类型', render: (_, o) => nameOf(o.pluginKey) },
          { title: '状态', render: (_, o) => <Tag color={phaseColor[o.phase]}>{o.statusLabel}</Tag> },
          { title: '申请人', dataIndex: 'ownerId' },
          { title: '提交时间', render: (_, o) => fmtTime(o.createdAt, 'YYYY-MM-DD HH:mm') },
          { title: '更新时间', render: (_, o) => <Typography.Text type="secondary">{fmtTime(o.updatedAt, 'MM-DD HH:mm')}</Typography.Text> },
        ]}
      />
      {q.hasNextPage && <div style={{ textAlign: 'center', marginTop: 12 }}><Button type="link" loading={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>查看更多</Button></div>}
    </>
  );
}
