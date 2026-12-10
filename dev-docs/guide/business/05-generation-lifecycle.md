# 图片与视频任务

## 任务记录

图片任务和视频任务是业务表上的一行，加上若干结果条目。它们描述「用户要生成什么」，还不是供应商受理。

| 写入口 | 数量 | 成功后能看到什么 |
|---|---|---|
| 普通创建 `POST /api/generation/image` 或 `/api/generation/video` | 1–16 | 一条排队中的业务任务记录 |
| 图片提交 `POST /api/generation/image/submit` | 1–32 | 一个公开任务 ID，任务下已有指定数量的待处理条目 |

两种入口创建的任务初始状态都是 0（排队）。视频任务需要提示词或首帧，时长范围是 0 到 86400 秒，最多两位小数。图片受理的事务和查询示例见[提交两张图片](../tech/07-image-submission.md)。

这两张表没有 `version` 列，Java 也没有。修改时的乐观锁用 `afv_resource_revision` 里该资源的最大 `resource_version`。

## 状态

| 值 | 含义 | 能否删除记录 |
|---|---|---|
| 0 | 排队 | 否 |
| 1 | 处理中 | 否 |
| 2 | 完成 | 能 |
| 3 | 失败 | 能 |
| 4、6 | Java 允许删除，枚举说明里没有单独名字 | 能 |
| 其他 | 未结束 | 否 |

不允许删除时返回 409。文案分别是「请等待图片生成结束后再删除记录」和「请等待视频生成结束后再删除记录」。删除只软删条目和任务，不写资源命令，也不要 `version` 或 `requestId`。前端 `deleteImage` / `deleteVideo` 只传 id。

## 从受理到完成

```mermaid
flowchart TD
  accept[受理 Echo] --> queue[作业 QUEUED]
  queue --> permit{执行身份仍有效?}
  permit -->|否| stop[取消或停止]
  permit -->|是| deadline{已过截止且不是 INGESTING?}
  deadline -->|是| unknown[FAILED 或 UNKNOWN_SUBMISSION]
  deadline -->|否| submit[准备并提交]
  submit --> poll[POLLING]
  poll --> ingest[INGESTING]
  ingest --> done[SUCCEEDED 并写结果]
```

Echo 受理后由 worker 检查身份、领取租约并执行。图片提交走同一条 outbox，在受理事务中创建图片任务和待处理条目。投递完成后图片作业进入 READY，等待图片执行器。

## 尚未实现

| 环节 | 状态 |
|---|---|
| `POST /api/generation/video/submit` | 待实现 |
| 真实图片、视频供应商 | 未做 |
| 按 `ai_model` 计算每人并发 | 未做。现在是固定 8 |
| 结果写入条目并维护 `success_count` | 图片执行器需要更新已有条目；视频尚未受理 |
| 合成、画布节点、ComfyUI、MCP、LLM/Agent | 未做 |
