# 作业队列

## 要解决什么

生成和媒体任务可以被多个进程领取，崩溃后能再领，但不能两个进程同时把同一次提交送给供应商。

## 在哪里

- 领取：`internal/generation/repo.go` 的 `Claim`
- 执行前判断：`internal/generation/worker.go` 的 `gateExecution`
- 身份：`Repository.ExecutionPermitted`

领取使用 `FOR UPDATE SKIP LOCKED`，写入 `owner_instance_id` 和 `owner_epoch`（自增代数）。心跳必须仍持有未过期租约。丢失租约的写入返回 `LEASE_LOST`。

### Fencing 防脑裂时序

```mermaid
sequenceDiagram
  participant A as Worker A (epoch=1)
  participant DB as MySQL
  participant B as Worker B (epoch=2)
  A->>DB: Claim 成功 (RUNNING, epoch=1, lease=T+90s)
  Note over A: 卡顿或网络中断 > 90s，心跳断开
  B->>DB: 租约到期后 Claim 接管 (epoch=2, lease=T+190s)
  A->>DB: 醒来尝试写回 Succeed(owner=A, epoch=1)
  DB-->>A: SelectLeasedJobForUpdate 0 行 → LEASE_LOST
  Note over DB: B 的状态与结果不受旧 Worker 覆盖
```

### 为什么同时有 `dispatch_lock` 与 `SKIP LOCKED`

`Claim` 先锁单行 `afv_generation_dispatch_lock`，再执行 `SelectClaimCandidates ... FOR UPDATE SKIP LOCKED`。原因是额度校验（`CountPermitHeldByActor < MaxUserRemoteJobs`）跨多条作业行，单靠 `SKIP LOCKED` 无法防止两个实例同时数出“7/8”后并发超发。代价是跨实例领取串行化（短事务）；高吞吐场景可拆成按用户/模型分桶锁。

### 候选集合与 Outbox 边界

- 当前远端生成 worker 只领取 ECHO 作业。候选状态是已到 `next_poll_at` 的 `READY` / `WAITING`，以及租约过期的 `RUNNING`。图片作业进入 `READY` 后等待图片执行器。[图片作业与业务任务状态](07-image-submission.md)
- 媒体队列仅领取 `WAITING`（到达 `next_run_at`）及租约过期的 `RUNNING`，保证新入队的 `QUEUED` 任务严格经过 `MEDIA_JOB_ACCEPTED` 发件箱投递。

### 优雅停机收尾

进程收到 `SIGINT`/`SIGTERM` 后取消外层 `gctx` 停止领取新任务；正在落盘的状态收尾（`BeginSubmission` / `WaitForNextPoll` / `Succeed` / `Fail` / `Cancel`）使用 `context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)`，避免停机瞬间截断数据库写入而人为制造 `UNKNOWN_SUBMISSION`。

## 截止时间

`gateExecution` 在阶段不是 `INGESTING` 且数据库 UTC 时间晚于 `deadline_at` 时停止任务。准备阶段记为 `FAILED`，文案是「准备超过等待期限，未提交供应商」。已经提交过的阶段记为 `UNKNOWN_SUBMISSION`，文案是「远端结果未知，已结束本地等待，原请求不会自动重发」。

`INGESTING` 表示供应商结果已经回到本地，正在入库。这时再按截止时间判失败，会把已经拿到的结果丢掉。Java `RemoteGenerationWorker` 同样排除这个阶段。

## 执行身份

执行前读取受理记录的 `context_json`：

- 有 `agentRunId`：本仓库没有 Agent 运行表，无法证明那次运行仍有效，任务停止。
- 有 `projectId`：发起人必须仍是该个人项目的拥有者，否则停止。
- 两者都没有：继续。当前 echo 受理就是这种。

准备阶段的失效沿用「已取消排队，尚未提交供应商」。更后的阶段使用 `EXECUTION_NOT_PERMITTED`。Java 对后一种情况是 `requestStop`，再靠供应商轮询收尾。这里没有真实轮询，所以直接停止，避免 stub 把失效任务标成成功。

## 额度

同一用户同时持有的远程作业许可仍是常量 `MaxUserRemoteJobs = 8`。图片受理已经从模型表读取 `max_concurrency` 并冻结到快照；当前 Echo worker 的额度判断仍使用上述常量。

`INGESTING` 不占新的许可，这和 Java `needsPermit` 一致。
