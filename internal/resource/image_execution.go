package resource

import (
	"context"
	"database/sql"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/sqlcdb"
)

type ImageExecutionSummary struct {
	ID              string `json:"id"`
	State           string `json:"state"`
	CancelRequested bool   `json:"cancelRequested"`
	CanControl      bool   `json:"canControl"`
}

func readableImageTask(ctx context.Context, q *sqlcdb.Queries, actor int64, publicID string) (sqlcdb.AfvImageTask, error) {
	row, err := q.GetImageTaskByPublicID(ctx, publicID)
	if err == sql.ErrNoRows {
		return row, apperr.NotFound("生图任务不存在")
	}
	if err != nil {
		return row, err
	}
	return row, RequireTaskRead(ctx, q, row.UserID, row.ProjectID, actor)
}

func imageExecutionSummaries(ctx context.Context, q *sqlcdb.Queries, ids []int64, actor int64) (map[int64]*ImageExecutionSummary, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.ListImageExecutionSummaries(ctx, ids)
	if err != nil {
		return nil, err
	}
	result := make(map[int64]*ImageExecutionSummary, len(rows))
	for _, row := range rows {
		result[row.TaskID] = &ImageExecutionSummary{
			ID: row.ID, State: row.State, CancelRequested: row.CancelRequested, CanControl: row.ActorUserID == actor,
		}
	}
	return result, nil
}

func imageExecutionSummary(ctx context.Context, q *sqlcdb.Queries, id, actor int64) (*ImageExecutionSummary, error) {
	summaries, err := imageExecutionSummaries(ctx, q, []int64{id}, actor)
	if err != nil {
		return nil, err
	}
	return summaries[id], nil
}

func (s *ContentQuery) ImageExecution(ctx context.Context, actor int64, publicID string) (*ImageExecutionSummary, error) {
	q := sqlcdb.New(s.db)
	task, err := readableImageTask(ctx, q, actor, publicID)
	if err != nil {
		return nil, err
	}
	summary, err := imageExecutionSummary(ctx, q, task.ID, actor)
	if err != nil {
		return nil, err
	}
	if summary == nil {
		return nil, apperr.Coded(409, "GENERATION_LEGACY_RECORD", "此历史任务没有可恢复执行记录")
	}
	return summary, nil
}
