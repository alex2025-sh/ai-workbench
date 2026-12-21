# 插件 demo 与接入说明

基于 `simplify`（fc23064）。演示一套通用插件机制：平台只认识清单与两个小接口，业务各自接入。

## 启动

需要 Go 1.24、Node 18+、MySQL 8.0。只使用独立的库 `wb_plugin_demo`、`wb_plugin_demo_biz`。

```bash
./deploy/demo.sh                                              # root 无密码、127.0.0.1:3306
WB_MYSQL='root:密码@tcp(127.0.0.1:3306)' ./deploy/demo.sh     # 其他连接；加 RESET=1 先清空 demo 库
cd web && npm ci && npm run dev                               # 另开终端，打开 http://127.0.0.1:5173
```

## 演示步骤

右上角切换身份。VipOps、Lark、IM、OSOP、AI 会话都是模拟的。

1. `ops`：任务类型 → VIP 大额净提现 → 编辑 → 节点，查看礼物插件的动作、数据绑定与任务走向；可以再添加「OSOP 查询」并发布（发布后新建的任务生效）。
2. `rm.alice`：打开 VIP 大额净提现 → 申请礼物。UID、站点已从任务带入且只读，选套组后提交。
3. `coe.frank`：待认领 → 认领 → 审批，写明原因后驳回。RM 已打开的面板会自动变成「已驳回」。
4. `rm.alice`：修改后重新提交。
5. `coe.frank`：再次认领，可以直接改内容后通过。后台立即建单，到计划发放时间后自动查询结果。为了尽快看到结果，把计划发放时间改成一分钟后。
6. 「我的申请」里可以随时查看：RM 看自己提交的，COE 看自己审批过的。

触发异常（见 `plugins/gift/mock`）：申请原因含「超时」= 建单成功但响应丢失；含「拒绝」= 业务方拒绝建单；UID 以 `04` 结尾 = 该 UID 发放失败（`rm.bob` 名下的 10000004）。

## 结构

```text
internal/plugin/    插件网关：清单、绑定、动作、申请审批流程、后台建单与查询。不含任何业务
plugins/            后端插件：每个目录一份 manifest.json + 可选的连接器；plugins.go 登记
web/src/plugin-sdk/ 前端插件只依赖它：类型、useObject、useInvoke、useIdemKey
web/src/plugin-host/扩展区宿主：标签、懒加载、错误隔离、services
web/src/plugins/    前端插件：每个目录一个，index.ts 登记
```

所有插件共用 5 个接口（`PluginService`）和 3 张表（`deploy/sql/plugin.sql`）。

## 接入一个新插件

| 类型 | 后端要写 | 前端要写 | 示例 |
|---|---|---|---|
| 纯界面 | 清单 | 组件 | `im` |
| 查询 | 清单 + `Reader` | 组件 | `osop` |
| 申请审批 | 清单 + `Requester` + 审批任务类型 | 组件 | `gift` |

然后在 `plugins/plugins.go` 和 `web/src/plugins/index.ts` 各加一行。`git show` OSOP 的提交可以看到完整改动。

约定：

- **写操作只经 `InvokeAction`**，带 `idem_key`；组件不直接调业务方的写接口。
- **绑定值只在服务端取**，缺省只读，前端传的同名参数会被覆盖。
- **界面只看 `allowed_actions` 与 `phase`**，不按角色判断。
- **`Dispatch` 用申请单号做幂等键**。业务方明确拒绝返回 `*Refused`；超时、断连返回普通错误，平台会用同一单号重试。
- 审批人是谁、驳回退给谁、通过后任务怎么走，都在审批任务类型里配置。

## 插件升级、AI 边界与业务方通知

插件随平台一起发布，接入方式不变。下面三样是平台侧的保护，插件不用写任何代码。

**插件升级的兼容检查**

- 启动时（rpc 与 worker）用当前清单检查全部已发布的任务类型（`bootstrap.CheckPlugins`）。引用了被删掉的动作、参数、结果，或者没有绑定新的必填参数，直接报错并指出任务类型和节点，不等到有人点按钮。
- 升级前可以用 `plugin.Diff(旧清单, 新清单)` 看差异：新增的动作不影响已发布的任务类型（节点上启用后才出现）；删动作、删参数、新增必填参数、改结果、删单据状态算不兼容；read 改成 commit 的动作不再对 AI 开放。
- 删掉的单据状态要特别小心：停在这个状态的进行中单据，查询结果会对不上清单。

**AI 只能调用查询动作**

- `Caller.Agent` 表示由 AI 代为调用。AI 只能调用 `risk: read` 且 `handler: connector:read` 的动作；提交、审批、撤回、打开界面一律拒绝（`ErrForbidden`），只能由人在界面上点击。
- `AgentActions(节点)` 返回节点上可以交给 AI 的动作，用来生成 AI 的工具列表。

**业务方的状态变化通知**

- `Notify(插件, 申请单号)`：业务方状态变了时通知平台，平台把这张单据的下次查询提前到现在并立即查一次。申请单号就是 `Dispatch` 的幂等键，业务方本来就有。
- 通知不带状态，状态永远由 `Requester.Sync` 读回。所以通知重复、乱序、早于建单返回，或者丢了，都不会写错状态；丢了就按原来的时间照常轮询。
- 审批中、已到终态、正在被处理，或一分钟内本来就会查的单据，通知什么也不做。
- 还没接到 gRPC：需要在 `CallbackService` 加一个方法（改 proto 后 `make gen`）。

## 礼物表单与 VipOps 的对应

| 表单 | 建单接口 | 说明 |
|---|---|---|
| 任务名称 | `job_name` | |
| 发放类型 | `job_type` | 固定 `manual=1`，接口不接收 auto |
| 站点 | `site_id` | `EU` / `BYBIT`，总是明确传给 `ListGiftSets` |
| 礼物套组 | `gift_set_logical_id` | 来自 `ListGiftSets`，服务端再校验一次归属 |
| 过期方式 | `expire_type` + `expire_at` / `expire_ttl_days` | 1 = 绝对，2 = 相对 |
| 计划发放时间 | `distribution_date` | 秒 |
| 用户 UID | `user_id` | 1–10 个 |
| 申请原因 | `remark` | |

发放逻辑（Distribute Logic）必填，取值 Birthday Gift / Upgrade Gift / Welcome Gift。建单接口目前没有对应字段，所以只保存在申请单里供审批和查询，**不会传给 VipOps**；业务方加字段后在 `gift.go` 的 `Dispatch` 里补映射。

## demo 没有做的

动作级 BSP 权限（现在按任务处理人与申请人判断）、AI 调用动作的接入（边界已有，见上）、真实 IM SDK、近期礼物记录校验、`vip_level`、连接 VipOps 的 TLS 与鉴权。
