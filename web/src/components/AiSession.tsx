// AI 会话（模拟）：只演示插件怎么把内容交给会话。插件只能填草稿，发送永远由人点击。
import { Button, Card, Input, Typography } from 'antd';
import { useState } from 'react';
import { useHost } from '../plugin-host/PluginHost';

export function AiSession({ taskId }: { taskId: string }) {
  const { drafts, setDraft } = useHost();
  const [sent, setSent] = useState<string[]>([]);
  const draft = drafts[taskId] ?? '';
  return (
    <Card size="small" title="AI 会话" extra={<Typography.Text type="secondary">模拟</Typography.Text>}>
      {sent.map((t, i) => (
        <div key={i} style={{ background: '#e6f4ff', borderRadius: 8, padding: '8px 12px', marginBottom: 8, whiteSpace: 'pre-wrap' }}>{t}</div>
      ))}
      <Input.TextArea aria-label="AI 会话输入框" autoSize={{ minRows: 2, maxRows: 8 }} placeholder="输入问题，或在 IM 里选择消息带入" value={draft} onChange={(e) => setDraft(taskId, e.target.value)} />
      <div style={{ textAlign: 'right', marginTop: 8 }}>
        <Button type="primary" size="small" disabled={!draft.trim()} onClick={() => { setSent((s) => [...s, draft]); setDraft(taskId, ''); }}>发送</Button>
      </div>
    </Card>
  );
}
