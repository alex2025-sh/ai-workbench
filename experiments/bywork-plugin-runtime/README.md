# bywork-plugin-runtime

Bywork plugin 方案的可运行原型：四个契约、四级接入、外部流程适配器、插件注册中心和按需启用。
用真实的 request-gift 礼品服务（代码原样拷贝在 `third_party/request-gift`，一行未改）做 4 级例子。

只是原型：内存存储、单进程、没有 UI。目的是验证边界和契约，不是上线代码。

放在 ai-workbench 的 `experiments/` 下，是一个独立的 Go module：根目录的 `go test ./...` 不会跑它，也不影响平台代码。

## 运行

```bash
cd experiments/bywork-plugin-runtime
go test -race ./...          # 18 个测试
go test -coverpkg=./... -cover ./platform/
```

需要 Go 1.27，会从 GitHub 拉 `alex2025-sh/ai-workbench`（用它自己的 `apischema.ValidateTaskType` 做校验）。

## 结构

```
contract/        四个契约：事件信封、能力（read/draft/write + agent/workflow/ui）、外部流程适配器、平铺表单
nodetypes/       节点类型注册 + 两段校验（原 schema 不动，注册的节点在运行时拼进 schema）
  external_process.go   唯一新增的通用节点：启动业务系统自己的流程，等结果
registry/        插件清单 v2、注册中心：提交 → 校验 → 审核（作者≠审核人）→ 发布 → 启用 → 回滚
process/         外部流程跟踪器（去重、乱序、早到、轮询补偿、人工任务、取消）+ 一次性确认令牌
runtime/         端点、能力调用路由（按调用方和会话启用情况放行）、最小流程运行器
adapters/giftadapter/   把礼品服务包成 4 级外部流程，状态映射到统一的 5 个状态
plugins/         四个示例插件：overdue-reminder(1级) appeal-recheck(2级) vip-insight(3级) request-gift(4级)
platform/        组装 + 全部测试
third_party/request-gift/   礼品服务原样拷贝
```

## 四级接入

| 级别 | 插件写什么 | 平台要改什么 | 示例 |
|---|---|---|---|
| 1 只配置 | task type + 内置节点 | 不改 | overdue-reminder |
| 2 配置 + 现有能力 | 加一个 skill_call 调平台已有能力 | 不改 | appeal-recheck |
| 3 新的无状态能力 | 自己起一个 HTTP 服务，清单里声明能力 | 不改 | vip-insight |
| 4 业务系统自有流程 | 业务系统实现 6 个操作的适配器 | 一次性加 external_process 节点，之后不改 | request-gift |

1 到 3 级的 task type 原样通过 ai-workbench 自己的校验器；`task_type.schema.json` 字节不变（测试里校验 sha256）。

## 探索中发现、需要调整方案的地方

1. 4 级不是完全零改动：需要一次性加一个通用的 `external_process` 节点。原型用运行时拼 schema 实现，文件本身不动，但这仍是一次平台契约变更，要按平台版本发。
2. 礼品必须由 RM 本人点提交。流程里自动启动时，节点要先建一个"确认启动"的人工任务（`confirm_by`），平台给本人签发一次性令牌（绑定人、任务、动作、表单值哈希）。
3. 礼品服务还在检查 `Gesture=="click"`。适配器在平台验过令牌后替它填上。建议业务服务改成校验平台签名的令牌。
4. 回调可能比 Start 的返回更早到（直发在 Start 内就完成了）。跟踪器要缓存早到事件；原型第一版就因此把早到事件误判成重复，被测试抓到后修复。
5. 礼品服务按任务只查得到"未完成"的申请，完成后进度工具返回空。完成后的状态要读平台自己的镜像（`Tracker.ByTask`），建议做一个平台通用的"流程状态"能力。
6. 礼品服务没有取消。平台记录"已请求取消但业务不支持"，不假装取消成功。
7. 现有 byworks `plugin.json` 的 taskTypes 用大写（`VIP_CASE_CREATED`），而 task type key 只能小写。注册中心会拒绝。
