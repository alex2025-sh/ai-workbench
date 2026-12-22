// 插件宿主：任务上的「插件」按钮把服务端给的 launch 交给对应的前端插件，在右侧抽屉里打开。
// 宿主只认 pluginKey，不认识具体业务；新增插件只在 plugins/index.ts 登记。
//
// launch 的结构是与后端的约定（docs/task-type-spec.md「前端插件」）：
//   pluginKey         打开哪个插件
//   input             mode（create / review / approve）与业务透传参数，原样交给插件
//   requiresAiTarget  有 AI 对话框时才生效，没有时忽略，按钮照常可用
//   eventPolicies     插件事件（如 submitted）→ 怎么交给 AI 对话框；没有 AI 对话框时忽略
import { Alert, Drawer, Spin } from 'antd';
import { createContext, Suspense, useCallback, useContext, useEffect, useMemo, useRef, useState, type ComponentType, type ReactNode } from 'react';
import type { PluginLaunch, TaskSummary } from '../api/types';
import { plugins } from './index';

export interface PluginProps {
  launch: PluginLaunch;
  /** 按钮所在的任务。 */
  task: TaskSummary;
  /** 上报插件事件，按 eventPolicies 交给 AI 对话框。 */
  emit: (event: string, data: Record<string, unknown>) => void;
  /** 操作完成：刷新页面并关闭。 */
  done: () => void;
}

/** 交给 AI 对话框的内容。mode 为 send 时直接发送，draft 时只填进输入框。 */
export interface AiContext {
  mode: 'send' | 'draft';
  contextType: string;
  data: Record<string, unknown>;
}

interface Opened {
  title: string;
  launch: PluginLaunch;
  task: TaskSummary;
  onChanged: () => void;
}

interface Host {
  open: (o: Opened) => void;
  setAiTarget: (fn: ((c: AiContext) => void) | undefined) => void;
}

const Ctx = createContext<Host | null>(null);

export function usePlugins(): Host {
  const h = useContext(Ctx);
  if (!h) throw new Error('usePlugins must be used inside PluginHost');
  return h;
}

/** AI 对话框调用它来接收插件事件；卸载后自动取消。 */
export function useAiTarget(fn: (c: AiContext) => void) {
  const { setAiTarget } = usePlugins();
  useEffect(() => {
    setAiTarget(fn);
    return () => setAiTarget(undefined);
  }, [fn, setAiTarget]);
}

export function PluginHost({ children }: { children: ReactNode }) {
  const [cur, setCur] = useState<Opened>();
  const ai = useRef<(c: AiContext) => void>();
  const setAiTarget = useCallback((fn: ((c: AiContext) => void) | undefined) => {
    ai.current = fn;
  }, []);
  const host = useMemo(() => ({ open: setCur, setAiTarget }), [setAiTarget]);
  const View: ComponentType<PluginProps> | undefined = cur && plugins[cur.launch.pluginKey];

  return (
    <Ctx.Provider value={host}>
      {children}
      <Drawer title={cur?.title} open={!!cur} onClose={() => setCur(undefined)} width={Math.min(520, window.innerWidth)} destroyOnClose>
        {cur &&
          (View ? (
            <Suspense fallback={<Spin style={{ display: 'block', margin: 48 }} />}>
              <View
                launch={cur.launch}
                task={cur.task}
                emit={(event, data) => {
                  const p = cur.launch.eventPolicies?.[event];
                  if (p) ai.current?.({ mode: p.mode, contextType: p.contextType, data });
                }}
                done={() => {
                  cur.onChanged();
                  setCur(undefined);
                }}
              />
            </Suspense>
          ) : (
            <Alert type="error" showIcon message={`前端没有登记插件 ${cur.launch.pluginKey}`} />
          ))}
      </Drawer>
    </Ctx.Provider>
  );
}
