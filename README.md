# ai-fusion-video-go

融光后端 **Java → Go** 对照实现。与原 Java 仓共用同一 MySQL（strangler），接口契约对齐。

- GitHub: https://github.com/zhazhahehedian/ai-fusion-video-go
- 协作规则: [AGENTS.md](AGENTS.md)

## 技术栈

| 层 | 选择 |
|---|---|
| HTTP | chi |
| SQL | sqlc |
| 迁移 | goose |
| 数据库 | MySQL 8 |
| 任务队列 | MySQL 租约队列 |
| Redis | go-redis/v9 |

## 结构

```text
cmd/server          # 进程入口
internal/           # 业务与基础设施
db/migrations       # goose
db/queries          # sqlc
dev-docs/           # 需求跟踪
docker-compose.yml  # MySQL + Redis（43306/46379）
```

## 快速开始

```bash
cp .env.example .env
make docker-up
# WSL 推荐：
bash scripts/migrate-up.sh
bash scripts/run-server.sh
curl -s http://127.0.0.1:18080/healthz
```

`/healthz` 会探活 MySQL 与 Redis。

阶段 4 的 Echo 租约队列已通过 HTTP 验收；阶段 5 已提供分镜、资产及图片/视频任务的数据层。个人文生图已接入任务受理，接下来实现供应商执行和结果回写。[图片提交范围与请求示例](dev-docs/2-in-progress/20261207-image-submission/development-plan.md)
