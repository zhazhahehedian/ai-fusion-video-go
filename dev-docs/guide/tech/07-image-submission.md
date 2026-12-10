# 提交两张图片，数据库里会发生什么？

假设用户要生成两张「雪后山林」，模型支持一次请求生成多张图片。第一次提交成功后，接口返回一个公开 `taskId`。即使客户端因为响应超时再发一次同样的请求，也应拿回同一个 ID。沿着这个例子，可以看懂受理事务、幂等和作业领取各自负责哪一步。

## 先沿着客户端读一遍

| 客户端动作 | 能看到什么 |
|---|---|
| 登录后调用 `POST /api/generation/image/submit`，传入个人 `scope`、`requestId`、已启用的图片 `modelId`、提示词和 `count: 2` | 成功响应的 `data` 是公开任务 ID 字符串 |
| 用这个字符串请求 `GET /api/generation/image/{taskId}` | `count=2`、`successCount=0`、`status=0`，以及任务的数字主键 `id` |
| 用上一步的**数字主键**请求 `GET /api/generation/image/{id}/items` | 两条待处理记录，每条都有自己的 `id`，`imageUrl` 为空 |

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

1. handler 从会话取当前用户。请求里的 `scope.userId` 用于确认页面仍在同一账号下操作。若页面保留了切换账号前的值，服务返回 409。
2. `SubmitImage` 把解析后的请求结构序列化并计算 SHA-256。进入事务后，`LockImageSubmitter` 锁住当前启用用户的记录。同一用户的第二个图片提交会等第一个事务结束。带项目的请求还要校验项目归属。
3. 第二个事务按用户作用域和 `requestId` 查受理单。同种生成请求且内容摘要相同，复核任务仍可访问后返回原公开 ID。同一标识换了提示词，返回 409。这里重跑的是鉴权和查询，创建任务、条目和事件的步骤只执行一次。[受理逻辑](../../../internal/generation/image.go) · [用户行锁](../../../db/queries/image_submission.sql)

## 为什么图片作业到了 READY，页面仍显示排队？

```mermaid
flowchart LR
  A[受理事务提交] --> B[图片任务 status=0，条目已创建]
  A --> C[图片作业 QUEUED，受理事件待投递]
  C --> D[outbox 投递事务]
  D --> E[图片作业 READY，等待图片执行器]
```

任务表的 `status` 回答「用户的图片生成得怎么样了」。作业表的 `state` 回答「调度器能否把这项工作交给执行器」。Outbox 把图片作业置为 `READY`，当前 Go worker 的领取 SQL 只选 `kind='ECHO'`。所以同时看到任务 `status=0`、作业 `READY`、两个空图片地址，符合本阶段的实现。下一阶段，图片执行器需要按作业中的条目 ID 写回结果，并汇总任务的 `success_count`。[事件投递](../../../internal/generation/outbox.go) · [作业领取条件](../../../db/queries/generation.sql)

## 用测试检查自己的理解

- **把相同的提交并发发六次，会多出几条记录？** 在 `TestMySQLImageAdmission` 找到六个 goroutine 后的断言。它检查六次返回同一 ID，再逐表核对任务、条目、作业和事件的数量。末尾还故意让条目插入失败，检查事务是否留下半张受理单。[图片受理集成测试](../../../internal/generation/image_integration_test.go)
- **刚入队就轮询 Echo，会读到什么？** 此刻 `result_json` 可以是 SQL NULL。早先直接扫描到 JSON 类型会导致查询返回 500，现在 sqlc 把这列映射成可接收 NULL 的字节切片。`TestMySQLConcurrentEnqueueReplay` 在 worker 执行前就查受理单，验证客户端能读到作业且结果为空。[字段映射](../../../db/sqlc.yaml) · [排队状态回归测试](../../../internal/generation/mysql_integration_test.go)
