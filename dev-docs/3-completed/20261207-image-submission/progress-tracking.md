# 受理验收

- [x] HTTP 四次并发提交返回同一公开 ID；任务数量为 2、成功数为 0，两个条目均可查询。
- [x] 同标识修改提示词或提交账号范围不匹配返回 409，无效模型返回 400。
- [x] MySQL 集成测试验证入队事务回滚、条目与作业绑定、outbox 投递后图片作业进入 READY，Echo worker 跳过该作业。
- [x] 阶段 1：对照 Java 完成受理与外部契约加固（已受理任务禁通用修改与活动作业禁删、项目任务当前归属鉴权、机器错误码 `data.errorCode`、不含 `requestId` 的幂等摘要与重放锁序、协议/拆单键/存储有界查询、`GET /api/generation/executions/scope` 与 `GET /api/generation/image/{taskId}/execution`、`execution` 摘要视图）。
- [x] 阶段 2：完成持久化执行边界、实时三维并发额度（模型 `max_concurrency` / 用户 / 项目）与多页防饥饿领取、attempt 提交意图/不可变迟到回执/租约应用边界、统一锁序单事务图片条目写回与多作业聚合、`GENERATION_CHANGED` 发件箱投递。
- [x] 阶段 3A：新增 `00008` 迁移（`afv_media_resource`、`afv_media_blob`、`afv_image_item.version`），实现本地加密托管媒体 `media://` 两阶段登记与接管、`POST /api/media-resources/{id}/access` 票据签发、`GET/HEAD /api/media-content/{id}?ticket=...` 内容读取及更换默认存储后历史图片读回。
- [x] 阶段 3B/4：实现 OpenAI 同步生图客户端（URL 规范化、白名单字段、HTTP 代理、禁用付费 POST 重定向与重试、逐跳锁 IP 防 SSRF 下载）、五步恢复状态机与 `cmd/server` 开放 `ECHO/IMAGE` 领取；远端 MySQL 8.4.9 跑通全部 33 个集成测试（含 `Worker.Run` 假供应商 → 加密落盘 → 票据 HTTP 逐字节比对、拆单部分成功、无回执恢复零重提、503 下载退避恢复与 `api_hash` 漂移拦截）。
- [x] 真模型端到端冒烟：在远端隔离库（MySQL 8.4.9 + Redis + `cmd/server` 生产二进制）使用 OpenAI 兼容图片模型 `gpt-image-2.6-flare`（`count=1`）走通注册 → `scope` → `submit` → 90s 租约心跳自动续期（126.7s 出图）→ 磁盘 `.afvblob` 密文校验 → `POST /api/media-resources/{id}/access` 换票据 → `HEAD/GET /api/media-content/{id}?ticket=...` 读回 2.44 MB PNG 原图（验收图保留于 `.local/verification/2026-12-10-live-image-smoke/downloaded.png`，未入仓）。
- [x] 用户确认并归档至 `dev-docs/3-completed/20261207-image-submission/`（已补齐 `completion-summary.md` 与 `dev-docs/guide/tech/08-image-execution-and-media.md`）。
