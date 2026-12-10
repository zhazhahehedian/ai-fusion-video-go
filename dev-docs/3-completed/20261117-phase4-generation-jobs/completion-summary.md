# 阶段 4 验收

2026-12-07，在服务器隔离的 MySQL 8.4.9、Redis 8.6.0 和 Go 服务上完成 Echo HTTP 冒烟。健康检查、会话、重复提交复用受理单、轮询到 `SUCCEEDED / FINISHED` 以及结果读取均通过。

冒烟发现未完成作业的 `result_json` 为 SQL NULL 时，驱动扫描到 JSON 类型会返回 500。sqlc 已将该列映射为可空字节切片。MySQL 并发重放测试同时检查排队作业能立即读取。

媒体侧本次复验覆盖进程控制单测和 MySQL 并发入队。真实 ffmpeg 媒体任务的 HTTP 执行及视频合成均未纳入本次冒烟。
