# 图片提交与执行闭环验收

2026-12-10，个人范围、默认尺寸的纯文生图（OpenAI 同步协议）已在 Go 后端走通**提交受理 → 三维额度领取 → 真实生图 → 加密托管落盘 → 票据解密读回**完整闭环。

## 已落地范围

| 阶段 | 核心能力 | 对应提交 |
|---|---|---|
| 阶段 1 | `00007` 配置表迁移、`POST /api/generation/image/submit` 原子受理、已受理任务禁通用修改与活动作业禁删、项目任务当前归属鉴权、`data.errorCode` 机器错误码、不含 `requestId` 的幂等摘要与重放锁序、`GET /api/generation/executions/scope` 与 `GET /api/generation/image/{taskId}/execution`、`execution` 摘要视图 | `7f272d8` |
| 阶段 2 | 实时三维并发额度（模型 `max_concurrency` / 用户 / 项目）与多页防饥饿领取、付费请求 attempt 提交意图 / 不可变迟到回执 / 租约应用边界、统一锁序单事务图片条目写回与多作业聚合、`GENERATION_CHANGED` 发件箱确认 | `43b15e4` |
| 阶段 3A | `00008` 迁移（`afv_media_resource`、`afv_media_blob`、`afv_image_item.version`）、事务外图片解码与 AES-256-GCM 原子落盘、`STAGING → READY` 两阶段登记与接管清理、`POST /api/media-resources/{id}/access` 票据签发、`GET/HEAD /api/media-content/{id}?ticket=...` 内容读取、更换默认存储后历史图片读回 | `42727b3` |
| 阶段 3B/4 | OpenAI 同步生图协议客户端（URL 规范化、白名单字段、HTTP 代理、禁用付费 POST 重定向与重试、64 MiB 响应上限）、逐跳锁 IP 防 SSRF 下载器、五步崩溃恢复状态机、`cmd/server` 显式开启 `ECHO`/`IMAGE` 领取 | `7617295` |

## 验证摘要

- **静态检查与构建**：WSL 下 `make sqlc`、`go fmt`、`go vet ./...`、`go build ./cmd/server` 及全量单测全部通过。
- **远端 MySQL 8.4.9 集成测试**：**33 / 33 全部 PASS（零跳过）**，涵盖并发重放、单图拆单与正反序聚合、三维额度与 129 条满载防饥饿、迟到回执与旧 owner `ErrLeaseLost` 隔离、禁用用户拦截、本地加密落盘与权限移交失效、假供应商端到端票据逐字节比对、崩溃恢复零重提、`api_hash` 漂移拦截和聚合失败整笔回滚。
- **真模型生产二进制冒烟**：在远端隔离库（MySQL 8.4.9 + Redis + `cmd/server`）使用 OpenAI 兼容图片模型 `gpt-image-2.6-flare`（`count=1`），实测注册 → `scope` → `submit` → 跨 90 秒租约自动心跳续期（126.7s 出图）→ 磁盘 `.afvblob` 密文校验 → 票据换取与 `HEAD/GET` 解密读回 2.44 MB PNG 原图（画面核验完整，验收图存于 `.local/verification/2026-12-10-live-image-smoke/downloaded.png`，未入仓）。

## 遗留项与扩展边界

详见同目录 [technical-debt.md](technical-debt.md) 及长期讲解 [07 提交两张图片](../../guide/tech/07-image-submission.md)、[08 图片执行与托管媒体](../../guide/tech/08-image-execution-and-media.md)：团队权限、图生图参考图、指定尺寸、模板/预设、对象存储、SOCKS5 代理、ComfyUI、视频提交与任务主动取消留待后续需求推进。
