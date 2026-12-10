package generation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/sqlcdb"
)

var ErrAttemptConflict = apperr.Conflict("生成尝试的提交状态或回执冲突")

func (r *Repository) GetActiveAttempt(ctx context.Context, jobID string) (sqlcdb.AfvGenerationAttempt, error) {
	return sqlcdb.New(r.db).GetActiveGenerationAttempt(ctx, jobID)
}

// 仅首次从 PREPARING 跨过边界的调用者可以发出付费请求。
func (r *Repository) MarkAttemptSubmitting(ctx context.Context, claim Claim, attemptID string) error {
	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		q := sqlcdb.New(tx)
		job, sub, err := lockExecution(ctx, q, claim, false)
		if err != nil {
			return err
		}
		if !job.PermitHeld || job.Phase != PhasePreparing || job.ActiveAttemptID == nil || *job.ActiveAttemptID != attemptID {
			return ErrAttemptConflict
		}
		permitted, err := executionPermitted(ctx, q, sub)
		if err != nil {
			return err
		}
		if !permitted {
			return apperr.Forbidden("生成任务执行身份已失效")
		}
		n, err := q.MarkGenerationAttemptSubmitted(ctx, sqlcdb.MarkGenerationAttemptSubmittedParams{ID: attemptID, JobID: job.ID})
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrAttemptConflict
		}
		return q.BeginJobSubmission(ctx, sqlcdb.BeginJobSubmissionParams{ID: job.ID})
	})
}

// 回执属于已经发出的 attempt，与收到响应时的租约所有者无关。
func (r *Repository) RecordAttemptReceipt(ctx context.Context, attemptID string, providerTaskID *string, resultJSON json.RawMessage) error {
	var provider sql.NullString
	if providerTaskID != nil {
		if strings.TrimSpace(*providerTaskID) == "" {
			return errors.New("供应商任务标识为空")
		}
		provider = sql.NullString{Valid: true, String: *providerTaskID}
	}
	if resultJSON != nil && (!json.Valid(resultJSON) || bytes.Equal(bytes.TrimSpace(resultJSON), []byte("null"))) {
		return errors.New("供应商回执结果不是有效的非空 JSON")
	}
	if !provider.Valid && resultJSON == nil {
		return errors.New("回执缺少供应商任务标识和结果")
	}
	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		q := sqlcdb.New(tx)
		attempt, err := q.LockGenerationAttempt(ctx, attemptID)
		if err != nil {
			return err
		}
		if !attempt.SubmittedAt.Valid {
			return ErrAttemptConflict
		}
		if attempt.AcknowledgedAt.Valid {
			if attempt.ProviderTaskID != provider || (attempt.ResultJson == nil) != (resultJSON == nil) {
				return ErrAttemptConflict
			}
			if resultJSON == nil {
				return nil
			}
			// MySQL 的 JSON 比较忽略键顺序、排版差异，保留数值精度和数组次序。
			n, err := q.CountMatchingAttemptResult(ctx, sqlcdb.CountMatchingAttemptResultParams{ID: attemptID, Receipt: string(resultJSON)})
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrAttemptConflict
			}
			return nil
		}
		return q.StoreAttemptReceipt(ctx, sqlcdb.StoreAttemptReceiptParams{ID: attemptID, ProviderTaskID: provider, ResultJson: resultJSON})
	})
}

func (r *Repository) ApplyAttemptReceiptToIngesting(ctx context.Context, claim Claim, attemptID string) error {
	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		q := sqlcdb.New(tx)
		job, err := r.leased(ctx, q, claim, false)
		if err != nil {
			return err
		}
		if job.ActiveAttemptID == nil || *job.ActiveAttemptID != attemptID {
			return ErrAttemptConflict
		}
		attempt, err := q.GetActiveGenerationAttempt(ctx, job.ID)
		if err != nil {
			return err
		}
		if attempt.JobID != job.ID || !attempt.AcknowledgedAt.Valid || attempt.ResultJson == nil {
			return ErrAttemptConflict
		}
		if job.Phase == PhaseIngesting {
			return nil
		}
		if job.Phase != PhaseSubmitting && job.Phase != PhasePolling {
			return ErrAttemptConflict
		}
		return q.IngestJobReceipt(ctx, sqlcdb.IngestJobReceiptParams{ID: job.ID, ResultJson: attempt.ResultJson, ProviderTaskID: attempt.ProviderTaskID})
	})
}
