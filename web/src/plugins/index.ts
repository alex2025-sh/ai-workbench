// 前端插件登记：pluginKey → 组件，按需加载。任务类型的 nodes[].plugin.launch.pluginKey 指向这里。
import { lazy, type ComponentType } from 'react';
import type { PluginProps } from './host';

export const plugins: Record<string, ComponentType<PluginProps>> = {
  'gift.application': lazy(() => import('./gift/Application')),
};
