package generation

import (
	"context"
	"database/sql"
	"log/slog"
	"testing"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/media"
)

// 外部测试包需要装配真实 HTTP 路由。回环下载权限仅编入测试。
func ImageDatabaseForTest(t *testing.T) *sql.DB { return imageTestDB(t) }

func ImageWorkerForTest(db *sql.DB, repo *Repository, store *media.ManagedService) *Worker {
	executor := NewImageExecutor(db, store)
	executor.network = testImageNetwork()
	return NewWorkerWithImage(repo, slog.New(slog.DiscardHandler), executor)
}

func (w *Worker) ExecuteForTest(ctx context.Context, job Job) error {
	return w.execute(ctx, job)
}

func SubmitImageForTest(t *testing.T, db *sql.DB, count int32) string {
	return admitImage(t, db, 33, count, nil)
}
