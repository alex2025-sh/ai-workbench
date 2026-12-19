import { definePlugin } from '../../plugin-sdk';

export const osopPlugin = definePlugin({ key: 'osop', views: { query: () => import('./QueryView') } });
