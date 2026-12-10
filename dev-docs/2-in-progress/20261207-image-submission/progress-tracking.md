# 受理验收

- [x] HTTP 四次并发提交返回同一公开 ID；任务数量为 2、成功数为 0，两个条目均可查询。
- [x] 同标识修改提示词或提交账号范围不匹配返回 409，无效模型返回 400。
- [x] MySQL 集成测试验证入队事务回滚、条目与作业绑定、outbox 投递后图片作业进入 READY，Echo worker 跳过该作业。
- [x] 阶段 1：对照 Java 完成受理与外部契约加固（已受理任务禁通用修改与活动作业禁删、项目任务当前归属鉴权、机器错误码 `data.errorCode`、不含 `requestId` 的幂等摘要与重放锁序、协议/拆单键/存储有界查询、`GET /api/generation/executions/scope` 与 `GET /api/generation/image/{taskId}/execution`、`execution` 摘要视图）。
- [x] 阶段 2：完成持久化执行边界、实时三维并发额度（模型 `max_concurrency` / 用户 / 项目）与多页防饥饿领取、attempt 提交意图/不可变迟到回执/租约应用边界、统一锁序单事务图片条目写回与多作业聚合、`GENERATION_CHANGED` 发件箱投递，并在远端 MySQL 8.4.9 跑通全部 22 个集成测试（生产默认仍仅领取 `ECHO`）。
- [ ] 阶段 3–4：接入 OpenAI 同步生图执行器与 `media://` 本地托管媒体（含对照迁移），开放 `IMAGE` 领取并完成端到端验收。
