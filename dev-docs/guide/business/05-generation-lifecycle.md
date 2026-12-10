# 图片与视频任务

## 任务记录

图片任务和视频任务是业务表上的一行，加上若干结果条目。它们描述「用户要生成什么」，还不是供应商受理。

| 写入口 | 数量 | 成功后能看到什么 |
|---|---|---|
| 普通创建 `POST /api/generation/image` 或 `/api/generation/video` | 1–16 | 一条排队中的业务任务记录 |
| 图片提交 `POST /api/generation/image/submit` | 1–32 | 一个公开任务 ID，任务下已有指定数量的待处理条目 |

两种入口创建的任务初始状态都是 0（排队）。视频任务需要提示词或首帧，时长范围是 0 到 86400 秒，最多两位小数。已通过 `submit` 受理的图片任务禁止再走普通 `PUT` 修改。图片受理与执行的详细机制见 [07 提交两张图片](../tech/07-image-submission.md) 与 [08 图片执行与托管媒体](../tech/08-image-execution-and-media.md)。

这两张主表没有 `version` 列，Java 也没有。修改时的乐观锁用 `afv_resource_revision` 里该资源的最大 `resource_version`。图片条目表 `afv_image_item` 在迁移 `00008` 中已补齐 `version` 列，用于执行器写回时的版本校验。

## 状态

| 值 | 含义 | 能否删除记录 |
|---|---|---|
| 0 | 排队 | 否 |
| 1 | 处理中 | 否 |
| 2 | 完成（全部成功） | 能 |
| 3 | 失败（零成功） | 能 |
| 4 | 已取消 | 能 |
| 6 | 部分失败（至少一张成功） | 能 |
| 其他 | 未结束 | 否 |

不允许删除时返回 409。文案分别是「请等待图片生成结束后再删除记录」和「请等待视频生成结束后再删除记录」；对于已受理的图片任务，若仍有未终结或仍持有远端额度的作业，也会返回 409 拒绝删除。删除在同一事务内校验当前项目权限，只软删条目和任务，不写资源命令，也不要 `version` 或 `requestId`。

## 从受理到完成

```mermaid
flowchart TD
  accept["受理 Echo / 个人文生图"] --> queue["作业 QUEUED → outbox → READY"]
  queue --> claim["三维额度领取（模型 / 项目 / 用户）"]
  claim --> permit{"身份、模型、api_hash、存储有效?"}
  permit -->|否| stop["FAILED 或 CANCELLED"]
  permit -->|是| intent["落 submitted_at 进入 SUBMITTING"]
  intent --> post["事务外单次付费 POST"]
  post -->|异常或无有效输出| unknown["UNKNOWN_SUBMISSION 绝不重发"]
  post -->|成功| ack["独立事务存不可变回执"]
  ack --> ingest["INGESTING 释放额度 → 下载与 AES 加密落盘"]
  ingest --> done["单事务写回条目并聚合任务与父单"]
```

个人范围、默认尺寸的纯文生图（OpenAI 同步协议）已打通整条链路：受理创建任务与待处理条目，outbox 推入 `READY`，生产 `Worker` 按模型 `max_concurrency`、项目和用户三维额度领取执行，事务外生图并加密落盘为 `media://`，单事务写回条目（递增 `version`）并聚合任务 `status`/`success_count` 与父单状态，前端经票据接口解密读图。

## 尚未实现

| 环节 | 状态 |
|---|---|
| `POST /api/generation/video/submit` 与视频供应商执行 | 待实现 |
| 生成任务主动取消接口 | 待实现 |
| 团队权限、参考图（图生图）、指定尺寸、模板/能力预设、对象存储、SOCKS5 代理 | 待实现（当前显式拒绝） |
| 合成、画布节点、ComfyUI、MCP、LLM/Agent | 未做 |
