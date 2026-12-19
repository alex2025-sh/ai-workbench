// IM 面板（模拟）：真实版本里消息来自 IM 的 SDK，这里用固定样例。
// 演示插件怎么把内容交给宿主：勾选消息 → services.emit({ type: 'ai.draft' }) → 填进 AI 会话的输入框，由人确认后发送。
import { useQuery } from '@tanstack/react-query';
import { Alert, Button, Checkbox, Spin, Typography } from 'antd';
import { useState } from 'react';
import type { PluginProps } from '../../plugin-sdk';

const messages = [
  { id: 1, mine: false, text: '你好，我最近想把一部分资金先转出去。' },
  { id: 2, mine: true, text: '好的，方便了解一下是什么原因吗？我看看能不能帮到您。' },
  { id: 3, mine: false, text: '主要是上次提现审核等了比较久，体验不太好。' },
  { id: 4, mine: false, text: '另外生日那个月也没收到礼物，是不是没有了？' },
];

export default function ChatView({ action, taskId, services }: PluginProps) {
  const [picked, setPicked] = useState<number[]>([]);
  const open = useQuery({ queryKey: ['plugin', 'open', action, taskId], queryFn: () => services.open(action!), enabled: !!action && !!taskId });
  if (open.isPending) return <Spin style={{ display: 'block', margin: 48 }} />;
  if (open.error) return <Alert type="error" showIcon message={open.error.message} />;
  const uid = open.data.bound.find((b) => b.name === 'uid')?.display;
  const send = () => {
    const quoted = messages.filter((m) => picked.includes(m.id)).map((m) => `${m.mine ? '我' : '客户'}：${m.text}`);
    services.emit({ type: 'ai.draft', text: `请根据下面的对话给出回复建议：\n${quoted.join('\n')}` });
    setPicked([]);
  };
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      <Typography.Text type="secondary">与客户 {uid} 的会话 · 模拟数据</Typography.Text>
      {messages.map((m) => (
        <div key={m.id} style={{ display: 'flex', gap: 8, flexDirection: m.mine ? 'row-reverse' : 'row', alignItems: 'flex-start' }}>
          <Checkbox checked={picked.includes(m.id)} aria-label={`选择消息 ${m.id}`} style={{ marginTop: 8 }}
            onChange={(e) => setPicked((p) => (e.target.checked ? [...p, m.id] : p.filter((x) => x !== m.id)))} />
          <div style={{ background: m.mine ? '#e6f4ff' : '#f5f5f5', borderRadius: 8, padding: '8px 12px', maxWidth: '80%' }}>{m.text}</div>
        </div>
      ))}
      <Button type="primary" disabled={picked.length === 0} onClick={send}>
        带入 AI 会话{picked.length > 0 ? `（${picked.length} 条）` : ''}
      </Button>
    </div>
  );
}
