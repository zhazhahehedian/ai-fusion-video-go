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

阶段 4 的 Echo 租约队列、阶段 5 的分镜/资产/任务数据层，以及个人文生图全链路（受理 → 三维额度领取 → OpenAI 同步生图 → AES 本地托管 `media://` → 票据解密读图）均已完成并归档。学习讲解见 [技术讲解](dev-docs/guide/tech/README.md) 与 [业务逻辑讲解](dev-docs/guide/business/README.md)；最近一次需求验收见 [图片提交与执行闭环验收](dev-docs/3-completed/20261207-image-submission/completion-summary.md)。
