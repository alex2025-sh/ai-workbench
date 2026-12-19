import { definePlugin } from '../../plugin-sdk';

export const giftPlugin = definePlugin({ key: 'gift', views: { request: () => import('./RequestView') } });
