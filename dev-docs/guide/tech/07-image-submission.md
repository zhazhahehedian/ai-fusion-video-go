# 提交两张图片，数据库里会发生什么？

假设用户要生成两张「雪后山林」，模型支持一次请求生成多张图片。第一次提交成功后，接口返回一个公开 `taskId`。即使客户端因为响应超时再发一次同样的请求，也应拿回同一个 ID。沿着这个例子，可以看懂受理事务、幂等和作业领取各自负责哪一步。

## 先沿着客户端读一遍

| 客户端动作 | 能看到什么 |
|---|---|
| 登录后先调用 `GET /api/generation/executions/scope` | 拿到当前个人作用域 `{userId, teamId: null}` |
| 调用 `POST /api/generation/image/submit`，传入个人 `scope`、`requestId`、已启用的图片 `modelId`、提示词和 `count: 2` | 成功响应的 `data` 是公开任务 ID 字符串 |
| 用这个字符串请求 `GET /api/generation/image/{taskId}` 或 `GET /api/generation/image/{taskId}/execution` | 排队初始时 `count=2`、`successCount=0`、`status=0`，附带 `execution` 执行摘要和数字主键 `id` |
| 用上一步的**数字主键**请求 `GET /api/generation/image/{id}/items` | 两条记录（初始 `status=0, version=0`），完成后写回 `media://<resourceUUID>` 与递增后的 `version` |

例如，已登录用户编号为 7、本库启用的图片模型编号为 23 时，可以使用下面的请求体。复现时换成自己登录响应里的用户编号和本库的模型编号。

```json
{"requestId":"snow-01","scope":{"userId":7,"teamId":null},"modelId":23,"prompt":"雪后山林","count":2}
```

公开 ID 用来找到用户的任务。数字主键用来把条目关联到任务。还有一个受理 ID，它把本次提交产生的远端作业和 outbox 事件串起来，图片提交接口只向客户端返回公开 ID。[HTTP 入口](../../../internal/httpapi/generation_handler.go)

## 为什么结果还没回来，就能查到两条记录？

Java 的 `GenerationSubmissionService.submitImage` 在受理时就为每张预期图片分配条目。Go 的 `SubmitImage` 也在同一个 MySQL 事务里写下五类记录。[Go 受理实现](../../../internal/generation/image.go)

| 表 | 本例新增 | 这样写解决了什么问题 |
|---|---:|---|
| `afv_image_task` | 1 行 | 保存用户要什么，以及最终成功了几张 |
| `afv_generation_submission` | 1 行 | 保存请求标识、内容摘要、执行身份和模型快照，重试时能找到原任务 |
| `afv_image_item` | 2 行 | 每张预期图片都有独立的条目 ID，后续可以分别写回成功或失败 |
| `afv_remote_generation_job` | 1 行 | 作业输入的 `_resultItemIds` 记录上述两个条目 ID，指明这次执行负责哪些图片 |
| `afv_async_outbox` | 1 行 | 保存 `GENERATION_ACCEPTED` 事件，让投递器在事务提交后推进作业 |

若模型配置 `singleImagePerRequest=true`，两张图会拆成两个作业，每个作业对应一个条目。用户仍得到一个任务 ID。若创建条目时数据库报错，整个事务回滚，客户端可以用原请求标识重试。[模型配置与拆分依据](../../../internal/generation/image_model.go) · [事务提交与回滚](../../../internal/generation/tx.go)

## 两次提交同时到达，谁决定是否重放？

1. handler 从会话取当前用户。请求里的 `scope.userId` 用于确认页面仍在同一账号下操作。若页面保留了切换账号前的值，服务返回 409 及机器码 `GENERATION_SCOPE_CHANGED`。
2. `SubmitImage` 先校验身份与请求标识，再对**不含 `requestId` 的规范化业务输入**计算 SHA-256（避免 MySQL 大小写不敏感把 `Snow-1`/`snow-1` 误判冲突，并通过持久化版本兼容早期记录）。进入事务后，`LockImageSubmitter` 锁住启用用户，带项目时再锁归属项目。
3. 重放先查受理记录：命中时按统一锁序 `image_task → submission` 加锁复核摘要、类别与当前项目权限，相同返回原公开 ID，同键异参返回 409 `GENERATION_IDEMPOTENCY_CONFLICT`。仅首次受理才继续校验业务参数、模型、API 与默认本地存储。另外，已受理的任务不能再通过旧的 `PUT /api/generation/image` 修改；只要还有未终结或仍持额度的作业，也不能被删除。[受理逻辑](../../../internal/generation/image.go) · [用户行锁](../../../db/queries/image_submission.sql) · [防篡改与删除保护](../../../internal/resource/handlers/task_cmd.go)

## 作业进入 READY 之后发生什么？

```mermaid
flowchart LR
  A[受理事务提交] --> B[图片任务 status=0，条目已创建]
  A --> C[图片作业 QUEUED，受理事件待投递]
  C --> D[outbox 投递事务]
  D --> E[图片作业 READY]
  E --> F[图片执行器领取、生图、加密落盘与聚合]
```

任务表的 `status` 回答「用户的图片生成得怎么样了」。作业表的 `state` 回答「调度器能否把这项工作交给执行器」。生产入口 `cmd/server` 已开启 `ECHO` 和 `IMAGE` 领取并注入 OpenAI 同步图片执行器（默认的 `NewRepository(db)` 仍保留仅领 `ECHO` 用于隔离测试）。作业从 `READY` 往下如何控制三维额度、防止崩溃重复扣费、本地加密托管 `media://` 以及凭票据读图，见下一篇 [08 图片执行与托管媒体](08-image-execution-and-media.md)。

## 用测试检查自己的理解

- **把相同的提交并发发六次，会多出几条记录？** 在 `TestMySQLImageAdmission` 找到六个 goroutine 后的断言。它检查六次返回同一 ID，再逐表核对任务、条目、作业和事件的数量，并覆盖单图拆单和条目插入失败回滚。[图片受理集成测试](../../../internal/generation/image_integration_test.go)
- **受理后还能走普通 PUT 改提示词或强行删除吗？** 看 `TestMySQLImageTaskLifecycleAccess` 和 `TestMySQLImageAdmissionErrors`，验证已受理禁改、活动作业禁删、项目移交后权限隔离及四类机器错误码。[生命周期与错误码测试](../../../internal/generation/image_integration_test.go)
- **刚入队就轮询 Echo，会读到什么？** 此刻 `result_json` 可以是 SQL NULL。sqlc 把这列映射成可接收 NULL 的字节切片。`TestMySQLConcurrentEnqueueReplay` 在 worker 执行前就查受理单，验证客户端能读到作业且结果为空。[字段映射](../../../db/sqlc.yaml) · [排队状态回归测试](../../../internal/generation/mysql_integration_test.go)
