# 图片提交受理

对照 Java 的 `ImageGenerationController.submit` 和 `GenerationSubmissionService.submitImage`，先接个人范围、默认尺寸的纯文生图。使用已配置、启用的 OpenAI 图片协议模型和本地存储。配置表为空时沿用 Java 的内置本地存储约定。

| 操作 | 契约 |
|---|---|
| 提交 | `POST /api/generation/image/submit` 验证会话范围、项目归属及模型，返回公开任务 ID 字符串 |
| 受理 | 一个事务创建图片任务、指定数量的待处理条目、模型快照、远端作业和 outbox；依据模型的单图配置拆分作业 |
| 重放 | 同一用户和请求标识复用任务，内容变化返回 409 |
| 查询 | 公开 ID 查询任务；用返回的数字 `id` 查询条目 |

最小请求示例，其中 `scope.userId` 来自当前登录响应，`modelId` 使用本库启用的模型编号。

```json
{"requestId":"image-demo-1","scope":{"userId":1,"teamId":null},"modelId":23,"prompt":"雪后山林","count":2}
```
