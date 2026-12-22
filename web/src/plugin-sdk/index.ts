// 插件 SDK：插件组件只依赖这个目录，不引用宿主的页面、路由和接口客户端，可以整个搬到正式工程。
//
// - 动作统一经 services.invoke 交给服务端的插件网关；组件不直接调业务方的写接口；
// - 单据状态统一从 useObject 读取，提交后由轮询更新，组件不自己维护流程状态；
// - 影响宿主的操作（如把内容带进 AI 会话）用 services.emit 提出，由宿主决定怎么做。
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useRef, type ComponentType } from 'react';

export type Phase = 'IN_PROGRESS' | 'REJECTED' | 'SUCCEEDED' | 'PARTIAL' | 'FAILED' | 'CANCELED';

export interface ObjectRef {
  type: string;
  id: string;
}

export interface ObjectEvent {
  action: string;
  label: string;
  actor: string;
  note: string;
  at: string;
}

/** 一张可能重复的其他申请。 */
export interface SimilarObject {
  id: string;
  statusLabel: string;
  ownerId: string;
  /** 重复的内容，直接展示。 */
  matched: string[];
  createdAt: string;
}

/** 插件单据。phase 是平台统一的阶段，status 是业务自己的状态，只用来展示。 */
export interface ObjectView<T = unknown> {
  ref: ObjectRef;
  pluginKey: string;
  version: string;
  revision: string;
  phase: Phase;
  status: string;
  statusLabel: string;
  /** 当前用户现在可以执行的动作，按钮只按它显示。 */
  allowedActions: string[];
  data: T;
  ownerId: string;
  originTaskId: string;
  flowTaskId: string;
  externalId: string;
  lastError: string;
  createdAt: string;
  updatedAt: string;
  history: ObjectEvent[];
  /** 可能重复的其他申请，只在还没建单时有；只提示，不拦截。 */
  similar: SimilarObject[];
}

/** 服务端求好的绑定参数。editable 为 false 时只读，改了也不会生效。 */
export interface BoundField {
  name: string;
  label: string;
  display: string;
  editable: boolean;
}

export interface OpenResult<T = unknown> {
  bound: BoundField[];
  object?: ObjectView<T>;
}

export type InvokeResult<T = unknown> =
  | { result: 'DONE' | 'ACCEPTED'; object: ObjectView<T> }
  | { result: 'REJECTED'; message: string };

export interface InvokeArgs {
  input: object;
  idemKey: string;
  object?: ObjectRef;
  expectRevision?: string;
}

/** 需要宿主处理的操作。 */
export type UiIntent = { type: 'ai.draft'; text: string };

export interface PluginServices {
  open<T>(action: string): Promise<OpenResult<T>>;
  /** 执行写动作。 */
  invoke<T>(action: string, args: InvokeArgs): Promise<InvokeResult<T>>;
  /** 执行查询类动作，返回业务数据。 */
  read<T>(action: string, input: object, object?: ObjectRef): Promise<T>;
  get<T>(ref: ObjectRef): Promise<ObjectView<T>>;
  emit(intent: UiIntent): void;
  close(): void;
}

export interface PluginProps {
  /** 用户点击的动作；从单据列表打开时为空。 */
  action?: string;
  /** 从哪个任务发起；从单据列表打开时为空。 */
  taskId?: string;
  object?: ObjectRef;
  /** 收起或切到别的标签时为 false：组件保持挂载，但应停止轮询。 */
  visible: boolean;
  /** 当前用户。 */
  user: string;
  services: PluginServices;
}

export interface PluginModule {
  key: string;
  /** 界面名（清单里的 views）→ 组件，按需加载。 */
  views: Record<string, () => Promise<{ default: ComponentType<PluginProps> }>>;
}

export const definePlugin = (m: PluginModule): PluginModule => m;

export const objectKey = (ref: ObjectRef) => ['plugin', 'object', ref.type, ref.id] as const;

/** 单据是否还会被后台或别人改变。 */
export const isOpen = (phase: Phase) => phase === 'IN_PROGRESS' || phase === 'REJECTED';

/** 读取单据；可见时进行中每 5 秒、被驳回每 15 秒刷新一次（别人可能重提或撤回），到终态自动停止。 */
export function useObject<T>(services: PluginServices, ref: ObjectRef | undefined, visible: boolean) {
  return useQuery({
    queryKey: objectKey(ref ?? { type: '', id: '' }),
    queryFn: () => services.get<T>(ref!),
    enabled: !!ref && visible,
    refetchInterval: (q) => {
      const phase = (q.state.data as ObjectView | undefined)?.phase;
      return phase === 'IN_PROGRESS' ? 5_000 : phase === 'REJECTED' ? 15_000 : false;
    },
  });
}

/** 执行写动作，成功后直接用返回的单据更新缓存。先取消进行中的轮询，避免旧结果盖掉新状态。 */
export function useInvoke<T>(services: PluginServices) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ action, args }: { action: string; args: InvokeArgs }) => services.invoke<T>(action, args),
    onSuccess: async (r) => {
      if (!('object' in r)) return;
      await qc.cancelQueries({ queryKey: objectKey(r.object.ref) });
      qc.setQueryData(objectKey(r.object.ref), r.object);
      void qc.invalidateQueries({ queryKey: ['plugin', 'list'] });
    },
  });
}

/** 幂等键：内容不变时重复点击、网络错误后重试都用同一个键；内容变了就换新的。 */
export function useIdemKey() {
  const last = useRef<{ payload: string; key: string }>();
  return {
    of(payload: unknown): string {
      const p = JSON.stringify(payload);
      if (last.current?.payload !== p) last.current = { payload: p, key: crypto.randomUUID() };
      return last.current.key;
    },
    reset() {
      last.current = undefined;
    },
  };
}
