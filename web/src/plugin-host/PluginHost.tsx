// 扩展区宿主：管理右侧打开的插件标签、加载组件、提供 services，并把插件的动作结果通知给页面。
//
// 宿主不认识任何具体插件：动作 → 界面的对应关系来自清单，界面 → 组件的对应关系来自 src/plugins。
// 收起或切换标签时组件保持挂载（hidden），未提交的表单不会丢；React 18.2 没有 <Activity>。
import { CloseOutlined, DoubleRightOutlined } from '@ant-design/icons';
import { QueryClient, QueryClientProvider, useQuery, useQueryClient } from '@tanstack/react-query';
import { Alert, App as AntApp, Button, Grid, Space, Spin, Tabs, Tooltip, Typography } from 'antd';
import { Component, createContext, lazy, Suspense, useCallback, useContext, useEffect, useMemo, useState, type ComponentType, type ReactNode } from 'react';
import { pluginApi } from '../api/plugins';
import type { Manifest } from '../api/types';
import type { ObjectRef, PluginProps, PluginServices } from '../plugin-sdk';
import { pluginModules } from '../plugins';

interface Tab {
  id: string;
  title: string;
  plugin: string;
  view: string;
  action?: string;
  taskId?: string;
  object?: ObjectRef;
}

interface Host {
  manifests: Manifest[];
  /** 从任务打开一个动作。 */
  openAction: (action: string, taskId: string, hint?: string) => void;
  /** 从列表或通知打开一张单据。 */
  openObject: (pluginKey: string, ref: ObjectRef) => void;
  /** 扩展区是否展开（页面据此减少列数）。 */
  expanded: boolean;
  /** 插件改变过任务的次数；页面把它放进依赖里即可刷新。 */
  changes: number;
  /** AI 会话草稿：任务 id → 文字。 */
  drafts: Record<string, string>;
  setDraft: (taskId: string, text: string) => void;
}

const Ctx = createContext<Host | null>(null);

export function useHost(): Host {
  const h = useContext(Ctx);
  if (!h) throw new Error('useHost must be used inside PluginHost');
  return h;
}

export const useManifests = () => useQuery({ queryKey: ['plugin', 'manifests'], queryFn: pluginApi.list, staleTime: Infinity });

// 每个界面只创建一次 lazy 组件，否则重新渲染会丢掉组件状态
const components = new Map<string, ComponentType<PluginProps>>();
function componentOf(plugin: string, view: string): ComponentType<PluginProps> | undefined {
  const key = `${plugin}/${view}`;
  const load = pluginModules.find((m) => m.key === plugin)?.views[view];
  if (!components.has(key) && load) components.set(key, lazy(load));
  return components.get(key);
}

/** 一个插件出错不影响工作台和其他插件。 */
class Boundary extends Component<{ children: ReactNode }, { error?: Error }> {
  state: { error?: Error } = {};
  static getDerivedStateFromError(error: Error) {
    return { error };
  }
  render() {
    if (!this.state.error) return this.props.children;
    return (
      <Alert type="error" showIcon message="这个插件出错了" description={this.state.error.message}
        action={<Button size="small" onClick={() => this.setState({ error: undefined })}>重新加载</Button>} />
    );
  }
}

export function PluginHost(props: { user: string; children: ReactNode }) {
  // 缓存按用户隔离：切换身份时 App 用 key 重建整个宿主
  const client = useMemo(() => new QueryClient({ defaultOptions: { queries: { retry: 1 } } }), []);
  return (
    <QueryClientProvider client={client}>
      <Inner {...props} />
    </QueryClientProvider>
  );
}

function Inner({ user, children }: { user: string; children: ReactNode }) {
  const { message } = AntApp.useApp();
  const { data: manifests = [] } = useManifests();
  const [tabs, setTabs] = useState<Tab[]>([]);
  const [active, setActive] = useState<string>();
  const [collapsed, setCollapsed] = useState(false);
  const [changes, setChanges] = useState(0);
  const [drafts, setDrafts] = useState<Record<string, string>>({});
  const screens = Grid.useBreakpoint();
  const qc = useQueryClient();

  // 别人改了单据（COE 驳回、后台发放完成）时，轮询拿到的版本会变：通知任务页一起刷新，任务历史和按钮跟着更新
  useEffect(() => {
    const seen = new Map<string, number>();
    return qc.getQueryCache().subscribe((e) => {
      const key = e.query.queryKey;
      if (e.type !== 'updated' || key[0] !== 'plugin' || key[1] !== 'object') return;
      const v = (e.query.state.data as { version?: number | string } | undefined)?.version;
      if (v === undefined) return;
      const id = JSON.stringify(key);
      const before = seen.get(id);
      seen.set(id, Number(v));
      if (before !== undefined && before !== Number(v)) setChanges((n) => n + 1);
    });
  }, [qc]);

  const show = useCallback((t: Tab) => {
    // 同一个标签可能早就打开过：单据在这期间会被别人改变，重新打开时一律取最新的
    void qc.invalidateQueries({ queryKey: ['plugin', 'object'] });
    void qc.invalidateQueries({ queryKey: ['plugin', 'open'] });
    setTabs((ts) => (ts.some((x) => x.id === t.id) ? ts.map((x) => (x.id === t.id ? { ...x, action: t.action } : x)) : [...ts, t]));
    setActive(t.id);
    setCollapsed(false);
  }, [qc]);

  const openAction = useCallback(
    (action: string, taskId: string, hint?: string) => {
      const m = manifests.find((x) => x.actions.some((a) => a.key === action));
      const a = m?.actions.find((x) => x.key === action);
      if (!m || !a?.view) {
        message.error('没有找到这个插件动作，请刷新页面');
        return;
      }
      show({ id: `${m.key}/${a.view}/task/${taskId}`, title: hint ? `${m.views[a.view].title} · ${hint}` : m.views[a.view].title, plugin: m.key, view: a.view, action, taskId });
    },
    [manifests, message, show],
  );

  const openObject = useCallback(
    (pluginKey: string, object: ObjectRef) => {
      const m = manifests.find((x) => x.key === pluginKey);
      const view = m?.actions.find((a) => a.view)?.view;
      if (m && view) show({ id: `${m.key}/${view}/object/${object.id}`, title: `${m.views[view].title} · ${object.id.slice(-4)}`, plugin: m.key, view, object });
    },
    [manifests, show],
  );

  const setDraft = useCallback((taskId: string, text: string) => setDrafts((d) => ({ ...d, [taskId]: text })), []);

  const close = (id: string) => {
    const rest = tabs.filter((t) => t.id !== id);
    setTabs(rest);
    if (active === id) setActive(rest[rest.length - 1]?.id);
  };

  const servicesOf = (t: Tab): PluginServices => ({
    open: (action) => pluginApi.open(action, t.taskId),
    invoke: async (action, args) => {
      const r = await pluginApi.invoke(action, args, t.taskId);
      if (r.result !== 'REJECTED') setChanges((n) => n + 1);
      return r as never;
    },
    read: (action, input, object) => pluginApi.read(action, input, t.taskId, object),
    get: (ref) => pluginApi.get(ref),
    emit: (intent) => {
      if (intent.type === 'ai.draft' && t.taskId) {
        setDraft(t.taskId, intent.text);
        message.success('已填入 AI 会话的输入框，确认后由你发送');
      }
    },
    close: () => close(t.id),
  });

  const expanded = tabs.length > 0 && !collapsed;
  const wide = screens.lg !== false;
  const host: Host = { manifests, openAction, openObject, expanded: expanded && wide, changes, drafts, setDraft };

  return (
    <Ctx.Provider value={host}>
      <div style={{ display: 'flex', alignItems: 'flex-start', gap: 16 }}>
        <div style={{ flex: 1, minWidth: 0 }}>{children}</div>
        {tabs.length > 0 && collapsed && (
          <Tooltip title="展开扩展区" placement="left">
            <Button style={{ position: 'sticky', top: 16 }} icon={<DoubleRightOutlined rotate={180} />} onClick={() => setCollapsed(false)} aria-label="展开扩展区" />
          </Tooltip>
        )}
        <aside
          aria-label="扩展区"
          hidden={!expanded}
          style={{
            ...(expanded ? {} : { display: 'none' }),
            ...(wide
              ? { width: 460, flex: 'none', position: 'sticky', top: 16, height: 'calc(100vh - 112px)', border: '1px solid #f0f0f0', borderRadius: 8 }
              : { position: 'fixed', inset: 0, zIndex: 20 }),
            background: '#fff',
            overflow: 'auto',
            padding: '0 16px 16px',
          }}
        >
          <Tabs
            size="small"
            activeKey={active}
            onChange={setActive}
            items={tabs.map((t) => ({
              key: t.id,
              label: (
                <Space size={6}>
                  {t.title}
                  <CloseOutlined aria-label={`关闭 ${t.title}`} style={{ fontSize: 10, marginInlineEnd: 0 }}
                    onClick={(e) => { e.stopPropagation(); close(t.id); }} />
                </Space>
              ),
            }))}
            tabBarExtraContent={<Button type="text" size="small" icon={<DoubleRightOutlined />} onClick={() => setCollapsed(true)} aria-label="收起扩展区" />}
            style={{ position: 'sticky', top: 0, background: '#fff', zIndex: 2 }}
          />
          {tabs.map((t) => {
            const View = componentOf(t.plugin, t.view);
            return (
              <div key={t.id} hidden={t.id !== active} data-plugin={t.plugin}>
                <Boundary>
                  <Suspense fallback={<Spin style={{ display: 'block', margin: 48 }} />}>
                    {View ? (
                      <View action={t.action} taskId={t.taskId} object={t.object} user={user} visible={expanded && t.id === active} services={servicesOf(t)} />
                    ) : (
                      <Typography.Text type="danger">前端没有登记插件界面 {t.plugin}/{t.view}</Typography.Text>
                    )}
                  </Suspense>
                </Boundary>
              </div>
            );
          })}
        </aside>
      </div>
    </Ctx.Provider>
  );
}
