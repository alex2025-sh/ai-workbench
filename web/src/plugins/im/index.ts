import { definePlugin } from '../../plugin-sdk';

export const imPlugin = definePlugin({ key: 'im', views: { chat: () => import('./ChatView') } });
