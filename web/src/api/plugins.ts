// 插件网关的调用封装：把 proto JSON 转成 SDK 的类型，插件组件不接触 base64 与 snake_case。
import type { BoundField, InvokeArgs, InvokeResult, ObjectRef, ObjectView, OpenResult, Phase } from '../plugin-sdk';
import { call, decodeJson, encodeJson } from './client';
import type { Manifest, PbObjectView } from './types';

function toObject<T>(o: PbObjectView): ObjectView<T> {
  return {
    ref: o.ref,
    pluginKey: o.plugin_key,
    version: o.version,
    revision: o.revision,
    phase: o.phase.replace('PHASE_', '') as Phase,
    status: o.status,
    statusLabel: o.status_label,
    allowedActions: o.allowed_actions,
    data: decodeJson<T>(o.data_json) as T,
    ownerId: o.owner_id,
    originTaskId: o.origin_task_id,
    flowTaskId: o.flow_task_id,
    externalId: o.external_id,
    lastError: o.last_error,
    createdAt: o.created_at,
    updatedAt: o.updated_at,
    history: o.history,
    similar: (o.similar ?? []).map((s) => ({ id: s.id, statusLabel: s.status_label, ownerId: s.owner_id, matched: s.matched, createdAt: s.created_at })),
  };
}

const origin = (taskId?: string) => (taskId ? { task_id: taskId } : undefined);

interface InvokeResp {
  result: string;
  object: PbObjectView | null;
  message: string;
  data_json: string;
}

export const pluginApi = {
  list: async (): Promise<Manifest[]> => {
    const r = await call<{ manifest_json: string[] }>('plugin/list');
    return r.manifest_json.map((m) => decodeJson<Manifest>(m)!);
  },
  open: async <T>(action: string, taskId?: string): Promise<OpenResult<T>> => {
    const r = await call<{ bound: BoundField[]; object: PbObjectView | null }>('plugin/action/open', { action, origin: origin(taskId) });
    return { bound: r.bound, object: r.object ? toObject<T>(r.object) : undefined };
  },
  invoke: async <T>(action: string, a: InvokeArgs, taskId?: string): Promise<InvokeResult<T>> => {
    const r = await call<InvokeResp>('plugin/action/invoke', {
      action,
      origin: origin(taskId),
      input_json: encodeJson(a.input),
      idem_key: a.idemKey,
      object: a.object,
      expect_revision: a.expectRevision,
    });
    if (r.result === 'INVOKE_RESULT_REJECTED') return { result: 'REJECTED', message: r.message };
    return { result: r.result === 'INVOKE_RESULT_ACCEPTED' ? 'ACCEPTED' : 'DONE', object: toObject<T>(r.object!) };
  },
  read: async <T>(action: string, input: object, taskId?: string, object?: ObjectRef): Promise<T> => {
    const r = await call<InvokeResp>('plugin/action/invoke', { action, origin: origin(taskId), input_json: encodeJson(input), object });
    if (r.result === 'INVOKE_RESULT_REJECTED') throw new Error(r.message);
    return decodeJson<T>(r.data_json) as T;
  },
  get: async <T>(ref: ObjectRef): Promise<ObjectView<T>> => toObject<T>(await call<PbObjectView>('plugin/object/get', { ref })),
  objects: async (req: { scope: 'mine' | 'reviewed' | 'task'; taskId?: string; cursor?: string }) => {
    const r = await call<{ items: PbObjectView[]; next_cursor: string }>('plugin/object/list', {
      scope: req.scope,
      task_id: req.taskId,
      page: { cursor: req.cursor ?? '', page_size: 20 },
    });
    return { items: r.items.map((o) => toObject<unknown>(o)), next: r.next_cursor };
  },
};
