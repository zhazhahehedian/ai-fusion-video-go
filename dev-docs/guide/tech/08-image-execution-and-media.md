# 一张图片怎么从 READY 变成加密文件，再安全发回浏览器？

上一篇 [07 提交两张图片](07-image-submission.md) 讲到：受理事务提交后，outbox 把远端作业推到 `READY`，任务停在排队（`status=0`）。这一篇沿着剩下的后半程走完——**队列领取 → 付费调用 OpenAI → 事务外下载与 AES 加密落盘 → 多作业单事务聚合 → 凭短期票据解密读图**。

整个后半程最难的不是“调一次 HTTP 接口”，而是回答五个工程问题：怎么不超并发、怎么防止进程崩溃导致重复扣费、怎么防止下载图片时被 SSRF 拖库、为什么不把图片明文扔在静态目录、以及多个子作业同时结束怎么不把父任务写乱。

## 先看整条链路

```mermaid
flowchart TD
  ready["作业 READY"] --> claim["dispatch 锁内领取（模型 / 用户 / 项目三维额度）"]
  claim --> start["StartImageJob：任务 0→1，父单 RUNNING"]
  start --> prepare["NEW / PREPARING：复核身份、模型、api_hash、存储"]
  prepare --> intent["MarkAttemptSubmitting：落 submitted_at，进入 SUBMITTING"]
  intent --> post["事务外单次 POST /v1/images/generations"]
  post -->|成功取到输出| ack["RecordAttemptReceipt：独立短事务写不可变回执"]
  post -->|超时 / 429 / 5xx / 断连 / 3xx| unk["FailImageJob：UNKNOWN_SUBMISSION，绝不重发"]
  ack --> ingest["ApplyAttemptReceiptToIngesting：写检查点并立即释放远端额度"]
  ingest --> io["事务外下载 / 解 base64 → 探测格式 → AES-256-GCM 写 .afvblob"]
  io --> reg["短事务登记 afv_media_resource：STAGING → READY"]
  reg --> pub["PublishImageJobResults：单事务写回 media:// 并聚合任务与父单"]
  pub --> ticket["前端 POST /api/media-resources/{id}/access 换 5 分钟票据"]
  ticket --> read["GET / HEAD /api/media-content/{id}?ticket=… 解密输出原图"]
```

## 1. 为什么领取要查三维额度，还要分页扫？

Echo 阶段只看“每人最多 8 个远端作业”。接了真实图片模型后，瓶颈不止在用户：供应商对单个模型有并发上限，团队/项目也有配额，而且**模型可能随时被后台停用**。[领取实现](../../../internal/generation/claim.go)

- **三维实时额度**：在全局 `afv_generation_dispatch_lock` 短事务里，对需要新额度的 `IMAGE` 作业同时核对：
  1. 实时 `afv_ai_model.max_concurrency`（一个远端 HTTP 请求占 1 份，批量 `n=4` 占 1 份，拆成 4 个单图 job 则占 4 份）；
  2. 项目当前 `permit_held=TRUE` 数量（默认上限 `GENERATION_MAX_PROJECT_JOBS=64`）；
  3. 用户当前 `permit_held=TRUE` 数量（默认上限 `GENERATION_MAX_USER_JOBS=8`）。
- **失效模型不能无限等待**：如果一个排队作业对应的模型被删除、停用或并发上限改成 `0`，`claimPage` 不会把它往后推迟，而是**不发新额度直接领取**，交给执行层明确结案 `MODEL_UNAVAILABLE`，避免队列里攒一堆永远跑不动的僵尸任务。
- **防 128 候选饥饿**：单次查询 `LIMIT 128`。如果模型 A 已经满载、排队积压了 200 条，只扫第一页 128 条就放弃，空闲的模型 B 就会被彻底饿死。因此 `Claim` 先读取一次数据库 UTC 作为固定 `cutoff`，把满载候选按数据库时钟推迟 2 秒（变成严格晚于 `cutoff`），再提交短事务翻下一页（最多 8 页），既不长时间占锁，又能扫到后面的空闲模型。

生产入口在 `cmd/server/main.go` 通过 `NewRepositoryWithClaimOptions` 显式开启 `ECHO` 和 `IMAGE` 领取；默认构造函数 `NewRepository(db)` 仍只领 `ECHO`，用于隔离旧回归测试。[生产装配](../../../cmd/server/main.go)

## 2. 付费 POST 为什么拆成五步，而且绝不自动重试？

生图请求每次成功都会扣供应商费用。最危险的故障点在于：**请求已经发出去了，但还没来得及把结果写进数据库，进程崩溃或网络断开了**。如果像普通幂等接口那样自动重试，就会花两份钱。[尝试边界实现](../../../internal/generation/attempt.go) · [执行状态机](../../../internal/generation/image_worker.go)

1. **`NEW → PREPARING`**：创建或复用唯一的 `afv_generation_attempt`，在事务外加载模型快照、`afv_api_config`，并**再次核验**用户启用、项目归属、截止时间、模型启用、实时 `api_hash` 与受理时一致、默认本地存储有效、协议与代理合法。这一步任何失败都发生在发包之前，直接安全地标为 `FAILED`。
2. **`PREPARING → SUBMITTING`（跨过付费边界）**：在发 HTTP 之前，先用短事务 `MarkAttemptSubmitting` 把 `afv_generation_attempt.submitted_at` 写进库，作业进 `SUBMITTING`。**只要这个事务提交成功，后续就再也不能证明请求没发出去。**
3. **事务外单次 POST**：禁用 307/308 重定向自动重发，不做通用网络重试，设置 25 分钟请求超时与 64 MiB 响应上限；期间后台每 20 秒给 90 秒租约自动续期（真模型冒烟实测 126.7 秒出图不断租）。如果 POST 超时、断连、返回 4xx/429/5xx 或响应无法解析有效输出，一律记为 `UNKNOWN_SUBMISSION` 停下，绝不盲目重提。[OpenAI 协议客户端](../../../internal/generation/openai_image.go)
4. **独立短事务保存不可变回执**：一旦收到有效输出，立刻调 `RecordAttemptReceipt` 按 `attempt_id` 写 `result_json` 和 `acknowledged_at`。这个事务**只锁 attempt 行、不验当前租约**——哪怕刚才出图太慢导致租约被别人接管，旧 worker 仍然能把已经花钱买回来的回执安全落盘，同内容重复写幂等、不同内容报冲突。
5. **当前租约 owner 推进 `INGESTING` 并释放额度**：只有持有最新 `owner_epoch` 的 worker 才能调 `ApplyAttemptReceiptToIngesting` 把回执写进 `job.result_json`，同时立刻把 `permit_held` 置 `FALSE`——因为远端供应商已经干完活了，后续本地下载和落盘不该继续占着模型并发槽。崩溃恢复时看到 `SUBMITTING`：有回执就直接进 `INGESTING` 消费，绝不二次 POST；无回执则直接结案 `UNKNOWN_SUBMISSION`。

## 3. 拿到图片 URL 去下载，怎么防止 SSRF 和泄露 Key？

OpenAI 兼容接口的每个输出元素可能返回 `url` 或 `b64_json`（同元素优先 `url`，再读原始 base64 或图片 data URI）。如果直接拿 `http.DefaultClient.Get(url)` 去拉图，会踩两个安全坑：[下载器实现](../../../internal/generation/image_download.go)

- **把供应商 `api_key` 漏给第三方**：只有首次下载 URL 与 `afv_api_config` 里的供应商**协议、主机、有效端口完全同源**时，才附带 `Authorization: Bearer <key>`；一旦发生 301/302 重定向，立刻清除 `Authorization` 头。
- **SSRF 访问内网或云元数据**：下载器在每一跳都先解析 DNS、拒绝回环/私网/链路本地 IP，并在 `DialContext` 里**直接拨号到刚校验过的那个 IP**（防 DNS Rebinding），限制最多 5 跳、流式限长 32 MiB。HTTP 代理若配置了认证，凭据只交给代理连接，不发给目标站；未实现安全拨号的代理类型（如 SOCKS5）直接拒绝，绝不静默直连。

下载或磁盘出现临时错误时，worker 不会把已到手的回执扔掉，而是把作业放回 `WAITING / INGESTING`，按 `2、4、8…60` 秒退避只重试拉图（最多连续 8 次），并且 `INGESTING` 阶段不受 2 小时提交截止时间截断。

## 4. 为什么不直接存图片 URL，而要做 `media://` 本地加密托管？

供应商返回的临时签名 URL 几小时就会过期；而直接把明文 PNG 放在 `/media/**` 静态目录下，任何人猜到路径就能绕过项目权限下载，且换一次存储目录旧图链接就全断了。Go 侧对齐 Java 新版托管媒体设计（迁移 `00008`）：[迁移脚本](../../../db/migrations/00008_managed_media_and_item_version.sql) · [入库流程](../../../internal/media/managed.go) · [加密落盘](../../../internal/media/managed_blob.go) · [票据访问](../../../internal/media/managed_access.go)

| 设计点 | 做法 | 解决什么问题 |
|---|---|---|
| 事务外解码与加密 | 先校验大小（≤ 32 MiB）和分辨率（≤ 16M 像素）并真实解码 PNG/JPEG/WebP，再在事务外用 AES-256-GCM 加密写同目录临时文件、`fsync` 后原子 `rename` 到 `<basePath>/.afv-managed/<blobId>.afvblob` | 不在 DB 事务里做慢 IO；磁盘上不是明文图片；进程中途崩溃不留半截损坏文件 |
| 两阶段登记 + 接管 | 用稳定幂等键 `generation:image:<taskID>:item-<itemID>-image` 短事务写 `afv_media_resource`（`STAGING`）和独立代次的 `afv_media_blob`，写盘成功后再短事务切 `READY` | 同一张图下载重试时直接复用已 `READY` 资源；卡死的 `STAGING` 租约过期后可由新 `ingest_epoch` 接管并清理旧孤儿文件 |
| `media://` + 历史存储 ID | 图片条目只存 `media://<resourceUUID>`；`afv_media_blob` 记下写入时的 `storage_config_id`（零配置表为空时记 `0` 用 `LOCAL_STORAGE_BASE_PATH`，显式配置记正数 ID） | 以后在后台切换默认本地存储目录时，历史生成的图片仍按原 `storage_config_id` 准确读回 |
| 两步票据读图 | 前端登录调 `POST /api/media-resources/{id}/access` 验权后拿到 5 分钟 HMAC 签名票据，再由 `<img>` 标签无 Cookie 访问公开的 `GET/HEAD /api/media-content/{id}?ticket=…` | 兼容浏览器图片标签直连，同时每次读内容都会重验签名、有效期、资源版本及**当前项目归属**（项目移交后，旧所有者手里的未过期票据也会立刻失效） |

## 5. 多作业同时结束时，怎么保证不死锁、不覆盖状态？

如果模型开启了 `singleImagePerRequest=true`，一次 `count=2` 会拆成两个并发执行的子作业。早期 Echo 阶段单个作业结束直接改 `afv_generation_submission.state`，在多作业下会出现“先结束的写 `SUCCEEDED`，后失败的把它覆盖掉”或双向加锁死锁。

现在的聚合规则集中在 [image_lifecycle.go](../../../internal/generation/image_lifecycle.go)：

- **全局统一锁序**：所有业务写路径（启动、发布、失败、删除、提交重放）都严格遵守 `项目（如有）→ image_task → submission → job → 本批 item 按主键升序`，彻底消除交叉等待死锁。
- **单事务原子汇总**：终结本 job、校验并递增 `afv_image_item.version`、从数据库重算 `afv_image_task.success_count`（避免重试重复累加）、按 `item_index` 读取全部兄弟 job 算出父单状态、递增 `submission.revision` 并写入 `GENERATION_CHANGED` 到 `afv_async_outbox`，全部在同一短事务内提交或回滚。
- **父单状态优先级**（与兄弟完成顺序无关）：
  - 只要还有非终态子 job（注意：`UNKNOWN_SUBMISSION` 只有释放 `permit_held=FALSE` 后才算子项终态），任务保持 `status=1`，父单按 `CANCEL_REQUESTED > UNKNOWN_SUBMISSION > NEEDS_REVIEW > RUNNING`；
  - 全部子 job 终结后：全成功 → `SUCCEEDED`（`status=2`）；未全成功且已请求取消 → `CANCELLED`（`status=4`）；部分成功 → `PARTIAL_FAILED`（`status=6`）；零成功 → `FAILED`（`status=3`）。

## 6. 顺着测试读代码（推荐阅读顺序）

想快速消化整套实现，建议按下面四组测试逐个点进去看，每个测试都锁住了一条真实业务契约：

1. **协议与下载边界**：[openai_image_test.go](../../../internal/generation/openai_image_test.go) — URL 拼接规则、GPT 字段白名单、13 种付费 POST 失败/重定向零重试场景、跨源下载剥离 `Authorization` 头。
2. **三维额度、恢复边界与多作业聚合**：[image_execution_integration_test.go](../../../internal/generation/image_execution_integration_test.go) — 模型/用户/项目额度竞争、129 条满载防饥饿、拆单正反序一致、迟到回执与旧 owner `ErrLeaseLost` 隔离、outbox 故障整笔回滚。
3. **本地加密托管与票据权限**：[managed_test.go](../../../internal/media/managed_test.go) · [managed_integration_test.go](../../../internal/media/managed_integration_test.go) — 密文篡改拦截、STAGING 接管清理、项目移交后旧票据失效、更换默认存储仍可读旧图。
4. **整条链路端到端**：[image_e2e_integration_test.go](../../../internal/generation/image_e2e_integration_test.go) — 启动真实 `Worker.Run` 跑完 `SubmitImage → Outbox → 假 OpenAI 1 次 POST → 加密落盘 → 票据 HTTP 逐字节比对`，以及 `api_hash` 漂移拦截和 503 下载退避恢复。
