package generation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/sqlcdb"
)

type ImageItemOutput struct {
	ImageURL string
}

func resultItemIDs(raw json.RawMessage, first int64) ([]int64, error) {
	var input struct {
		Count int     `json:"count"`
		IDs   []int64 `json:"_resultItemIds"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return nil, fmt.Errorf("读取图片作业条目: %w", err)
	}
	if len(input.IDs) < 1 || len(input.IDs) > 32 || len(input.IDs) != input.Count || input.IDs[0] != first {
		return nil, errors.New("图片作业绑定条目的数量或首项不匹配")
	}
	seen := make(map[int64]bool, len(input.IDs))
	for _, id := range input.IDs {
		if id <= 0 || seen[id] {
			return nil, errors.New("图片作业绑定条目必须是互异正整数")
		}
		seen[id] = true
	}
	return input.IDs, nil
}

type imageChange func(context.Context, *sqlcdb.Queries, Job, sqlcdb.AfvGenerationSubmission) error

func (r *Repository) changeImageJob(ctx context.Context, claim Claim, allowCancel bool, change imageChange) error {
	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		q := sqlcdb.New(tx)
		job, sub, err := lockExecution(ctx, q, claim, allowCancel)
		if err != nil {
			return err
		}
		if sub.Kind != KindImage {
			return errors.New("作业不属于图片受理记录")
		}
		if change != nil {
			if err := change(ctx, q, job, sub); err != nil {
				return err
			}
		}
		return aggregateImageTask(ctx, q, sub)
	})
}

func (r *Repository) StartImageJob(ctx context.Context, claim Claim) error {
	return r.changeImageJob(ctx, claim, true, nil)
}

const missingImageOutputs = "供应商返回的结果数量不足"

func (r *Repository) PublishImageJobResults(ctx context.Context, claim Claim, outputs []ImageItemOutput) error {
	return r.changeImageJob(ctx, claim, false, func(ctx context.Context, q *sqlcdb.Queries, job Job, sub sqlcdb.AfvGenerationSubmission) error {
		if job.Phase != PhaseIngesting || job.ResultJSON == nil {
			return apperr.Conflict("缺少已完成的远端结果检查点")
		}
		permitted, err := executionPermitted(ctx, q, sub)
		if err != nil {
			return err
		}
		if !permitted {
			return apperr.Forbidden("图片任务执行身份已失效")
		}
		ids, err := lockImageItems(ctx, q, job, sub.TaskID, true)
		if err != nil {
			return err
		}
		state, code, message := StateSucceeded, "", ""
		switch {
		case len(outputs) > len(ids):
			state, code, message = StateFailed, "PROVIDER_OUTPUTS_EXCESS", "供应商返回的结果数量超过预期"
			outputs = nil
		case len(outputs) == 0:
			state, code, message = StateFailed, "PROVIDER_OUTPUTS_MISSING", missingImageOutputs
		case len(outputs) < len(ids):
			state, code, message = StatePartialFailed, "PROVIDER_OUTPUTS_MISSING", missingImageOutputs
		}
		for index, item := range ids {
			if index >= len(outputs) {
				if err := failBoundItem(ctx, q, item, message); err != nil {
					return err
				}
				continue
			}
			url := outputs[index].ImageURL
			if strings.TrimSpace(url) == "" {
				return errors.New("图片输出地址为空")
			}
			n, err := q.PublishBoundImageItem(ctx, sqlcdb.PublishBoundImageItemParams{
				ID: item.id, Version: item.version, ImageUrl: sql.NullString{String: url, Valid: true},
			})
			if err := checkImageItemWrite(n, err); err != nil {
				return err
			}
		}
		return finishJobKeepingResult(ctx, q, job.ID, state, code, message)
	})
}

func (r *Repository) FailImageJob(ctx context.Context, claim Claim, state, code, message string) error {
	switch state {
	case StateFailed, StateCancelled, StateUnknownSubmission:
	default:
		return fmt.Errorf("不支持的图片作业失败状态 %q", state)
	}
	return r.changeImageJob(ctx, claim, true, func(ctx context.Context, q *sqlcdb.Queries, job Job, sub sqlcdb.AfvGenerationSubmission) error {
		ids, err := lockImageItems(ctx, q, job, sub.TaskID, false)
		if err != nil {
			return err
		}
		for _, item := range ids {
			if err := failBoundItem(ctx, q, item, message); err != nil {
				return err
			}
		}
		return finishJobKeepingResult(ctx, q, job.ID, state, code, message)
	})
}

type boundImageItem struct {
	id      int64
	version int32
}

// 锁顺序独立于供应商输出顺序。返回原始顺序用于结果配对。
func lockImageItems(ctx context.Context, q *sqlcdb.Queries, job Job, taskID int64, requirePending bool) ([]boundImageItem, error) {
	ids, err := resultItemIDs(job.InputJSON, job.ItemID)
	if err != nil {
		return nil, err
	}
	order := slices.Clone(ids)
	slices.Sort(order)
	pending := make(map[int64]int32, len(ids))
	for _, id := range order {
		row, err := q.LockBoundImageItem(ctx, sqlcdb.LockBoundImageItemParams{ID: id, TaskID: taskID})
		if err != nil {
			return nil, fmt.Errorf("锁定任务 %d 的条目 %d: %w", taskID, id, err)
		}
		if row.Status.Valid && row.Status.Int32 == 0 {
			pending[id] = row.Version
		} else if requirePending {
			return nil, apperr.Conflict("图片条目已不在待处理状态")
		}
	}
	var items []boundImageItem
	for _, id := range ids {
		if version, ok := pending[id]; ok {
			items = append(items, boundImageItem{id, version})
		}
	}
	return items, nil
}

func failBoundItem(ctx context.Context, q *sqlcdb.Queries, item boundImageItem, message string) error {
	n, err := q.FailBoundImageItem(ctx, sqlcdb.FailBoundImageItemParams{
		ID: item.id, Version: item.version, ErrorMsg: sql.NullString{String: message, Valid: message != ""},
	})
	return checkImageItemWrite(n, err)
}

func checkImageItemWrite(n int64, err error) error {
	if err != nil {
		return err
	}
	if n != 1 {
		return apperr.Conflict("图片条目状态或版本已变更")
	}
	return nil
}

type imageAggregate struct {
	state   string
	status  int32
	message sql.NullString
}

func summarizeImageJobs(rows []sqlcdb.ListImageAggregateJobsRow, succeeded int64, cancelled bool) (imageAggregate, error) {
	var result imageAggregate
	var expected int64
	var pending, unknown, review bool
	for _, child := range rows {
		ids, err := resultItemIDs(child.InputJson, child.ItemID)
		if err != nil {
			return result, err
		}
		expected += int64(len(ids))
		if !result.message.Valid && child.ErrorMessage.Valid && child.ErrorMessage.String != "" {
			result.message = child.ErrorMessage
		}
		switch child.State {
		case StateSucceeded, StatePartialFailed, StateFailed, StateCancelled:
		case StateUnknownSubmission:
			unknown = true
			pending = pending || child.PermitHeld
		default:
			pending = true
			review = review || child.State == StateNeedsReview
		}
	}
	if succeeded > expected {
		return result, fmt.Errorf("任务成功条目数 %d 超过受理绑定条目数 %d", succeeded, expected)
	}
	switch {
	case pending:
		result.status = 1
		switch {
		case cancelled:
			result.state = StateCancelRequested
		case unknown:
			result.state = StateUnknownSubmission
		case review:
			result.state = StateNeedsReview
		default:
			result.state = StateRunning
		}
	case succeeded == expected:
		result.state, result.status = StateSucceeded, 2
	case cancelled:
		result.state, result.status = StateCancelled, 4
	case succeeded > 0:
		result.state, result.status = StatePartialFailed, 6
	default:
		result.state, result.status = StateFailed, 3
	}
	return result, nil
}

func aggregateImageTask(ctx context.Context, q *sqlcdb.Queries, sub sqlcdb.AfvGenerationSubmission) error {
	rows, err := q.ListImageAggregateJobs(ctx, sub.ID)
	if err != nil {
		return err
	}
	succeeded, err := q.CountSucceededImageItems(ctx, sub.TaskID)
	if err != nil {
		return err
	}
	result, err := summarizeImageJobs(rows, succeeded, sub.CancelRequested)
	if err != nil {
		return err
	}
	if err := q.UpdateImageTaskAggregate(ctx, sqlcdb.UpdateImageTaskAggregateParams{
		ID: sub.TaskID, Status: sql.NullInt32{Valid: true, Int32: result.status},
		SuccessCount: sql.NullInt32{Valid: true, Int32: int32(succeeded)}, ErrorMsg: result.message,
	}); err != nil {
		return err
	}
	if _, err := q.UpdateGenerationSubmissionState(ctx, sqlcdb.UpdateGenerationSubmissionStateParams{ID: sub.ID, State: result.state}); err != nil {
		return err
	}
	revision := sub.Revision + 1
	payload, err := json.Marshal(map[string]any{"submissionId": sub.ID, "state": result.state, "revision": revision})
	if err != nil {
		return err
	}
	return q.InsertAsyncOutbox(ctx, sqlcdb.InsertAsyncOutboxParams{
		EventKey: fmt.Sprintf("generation:%s:%d", sub.ID, revision), EventType: EventGenerationChanged,
		AggregateID: sub.ID, PayloadJson: payload,
	})
}
