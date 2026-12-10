# 受理验收

- [x] HTTP 四次并发提交返回同一公开 ID；任务数量为 2、成功数为 0，两个条目均可查询。
- [x] 同标识修改提示词或提交账号范围不匹配返回 409，无效模型返回 400。
- [x] MySQL 集成测试验证入队事务回滚、条目与作业绑定、outbox 投递后图片作业进入 READY，Echo worker 跳过该作业。
- [x] 对照 Java 完成受理与外部契约加固（已受理任务禁通用修改与活动作业禁删、项目任务当前归属鉴权、机器错误码 `data.errorCode`、不含 `requestId` 的幂等摘要与重放锁序、协议/拆单键/存储有界查询、`GET /api/generation/executions/scope` 与 `GET /api/generation/image/{taskId}/execution`、`execution` 摘要视图及单测/集成测试补强）。
- [x] 在远端 MySQL 8.4.9 环境复跑全量 11 个集成测试全部 PASS（含 `TestMySQLImageAdmission`、`TestMySQLImageTaskLifecycleAccess`、`TestMySQLVideoProjectTaskVisibility`、`TestMySQLImageAdmissionErrors` 及既有队列/内容命令集成测试）。
- [ ] 用户确认接口范围并推进图片执行闭环（领取/额度、OpenAI 同步执行器、托管本地存储、多作业聚合）。
