// 前端插件登记表。接入新插件：在本目录下加一个子目录，然后在这里加一行；key 与界面名要和后端清单一致。
import type { PluginModule } from '../plugin-sdk';
import { giftPlugin } from './gift';
import { imPlugin } from './im';
import { osopPlugin } from './osop';

export const pluginModules: PluginModule[] = [giftPlugin, imPlugin, osopPlugin];
