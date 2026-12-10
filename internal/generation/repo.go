package generation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/sqlcdb"
)

var ErrLeaseLost = apperr.Conflict("LEASE_LOST")

type Repository struct {
	db      *sql.DB
	options ClaimOptions
}

func NewRepository(db *sql.DB) *Repository {
	return &Repository{db: db, options: DefaultClaimOptions()}
}

// Now 读取数据库 UTC 时钟，与 Java GenerationJobRepository.now 一致。
func (r *Repository) Now(ctx context.Context) (time.Time, error) {
	return sqlcdb.New(r.db).DatabaseNow(ctx)
}

// ExecutionPermitted 对齐 Java GenerationExecutionIdentity.permitted 里本仓库能判断的部分。
// 带 agentRunId 的任务需要仍在运行的 AgentRun。本仓库没有这张表，无法证明运行有效，因此停止。
// 带 projectId 的任务必须仍是发起人拥有的个人项目。发起用户必须仍然启用。
func (r *Repository) ExecutionPermitted(ctx context.Context, submissionID string) (bool, error) {
	row, err := sqlcdb.New(r.db).GetGenerationSubmissionByID(ctx, submissionID)
	if err != nil {
		return false, err
	}
	return executionPermitted(ctx, sqlcdb.New(r.db), row)
}

func executionPermitted(ctx context.Context, q *sqlcdb.Queries, row sqlcdb.AfvGenerationSubmission) (bool, error) {
	if agentRunID(row.ContextJson) != "" {
		return false, nil
	}
	active, err := q.CountActiveGenerationActor(ctx, row.ActorUserID)
	if err != nil {
		return false, err
	}
	if active == 0 {
		return false, nil
	}
	if !row.ProjectID.Valid {
		return true, nil
	}
	_, err = q.GetOwnedProjectByID(ctx, sqlcdb.GetOwnedProjectByIDParams{
		ID:      row.ProjectID.Int64,
		OwnerID: row.ActorUserID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func agentRunID(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var body struct {
		AgentRunID string `json:"agentRunId"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return "invalid"
	}
	return strings.TrimSpace(body.AgentRunID)
}

func (r *Repository) Heartbeat(ctx context.Context, claim Claim) error {
	q := sqlcdb.New(r.db)
	n, err := q.HeartbeatRemoteGenerationJob(ctx, sqlcdb.HeartbeatRemoteGenerationJobParams{
		ID:              claim.ID,
		OwnerInstanceID: sql.NullString{String: claim.Owner, Valid: true},
		OwnerEpoch:      claim.Epoch,
	})
	if err != nil {
		return fmt.Errorf("续期生成租约 job_id=%s: %w", claim.ID, err)
	}
	if n != 1 {
		return fmt.Errorf("续期生成租约未命中 job_id=%s owner_epoch=%d", claim.ID, claim.Epoch)
	}
	return nil
}

func (r *Repository) WaitForNextPoll(ctx context.Context, claim Claim, seconds int, phase string, errCode, errMsg *string) error {
	if seconds < 1 {
		seconds = 1
	}
	if seconds > 60 {
		seconds = 60
	}
	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		q := sqlcdb.New(tx)
		job, err := r.leased(ctx, q, claim, true)
		if err != nil {
			return err
		}
		errorsCount := int32(0)
		if errCode != nil {
			errorsCount = job.Errors + 1
		}
		var code, msg sql.NullString
		if errCode != nil {
			code = sql.NullString{String: *errCode, Valid: true}
		}
		if errMsg != nil {
			msg = sql.NullString{String: *errMsg, Valid: true}
		}
		return q.ScheduleJobPoll(ctx, sqlcdb.ScheduleJobPollParams{
			Phase:             phase,
			DelaySeconds:      int32(seconds),
			ConsecutiveErrors: errorsCount,
			ErrorCode:         code,
			ErrorMessage:      msg,
			ID:                job.ID,
		})
	})
}

func (r *Repository) PrepareAttempt(ctx context.Context, claim Claim, attemptID string, requestJSON json.RawMessage) error {
	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		q := sqlcdb.New(tx)
		job, err := r.leased(ctx, q, claim, false)
		if err != nil {
			return err
		}
		if job.ActiveAttemptID != nil && *job.ActiveAttemptID != "" {
			return nil
		}
		attemptNo := int32(1)
		if err := q.InsertGenerationAttempt(ctx, sqlcdb.InsertGenerationAttemptParams{
			ID:          attemptID,
			JobID:       job.ID,
			AttemptNo:   attemptNo,
			RequestJson: requestJSON,
		}); err != nil {
			return err
		}
		return q.PrepareJobAttempt(ctx, sqlcdb.PrepareJobAttemptParams{
			ActiveAttemptID: sql.NullString{String: attemptID, Valid: true},
			ID:              job.ID,
		})
	})
}

func (r *Repository) BeginSubmission(ctx context.Context, claim Claim, attemptID, providerTaskID string) error {
	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		q := sqlcdb.New(tx)
		job, err := r.leased(ctx, q, claim, false)
		if err != nil {
			return err
		}
		if job.Kind != KindEcho {
			return errors.New("仅 Echo 作业使用模拟回执")
		}
		if err := q.AcknowledgeGenerationAttempt(ctx, sqlcdb.AcknowledgeGenerationAttemptParams{
			ProviderTaskID: sql.NullString{String: providerTaskID, Valid: true},
			ID:             attemptID,
		}); err != nil {
			return err
		}
		if err := q.BeginJobSubmission(ctx, sqlcdb.BeginJobSubmissionParams{
			ProviderTaskID: sql.NullString{String: providerTaskID, Valid: true},
			ID:             job.ID,
		}); err != nil {
			return err
		}
		_, err = q.UpdateGenerationSubmissionState(ctx, sqlcdb.UpdateGenerationSubmissionStateParams{
			State: StateRunning,
			ID:    job.SubmissionID,
		})
		return err
	})
}

func (r *Repository) Succeed(ctx context.Context, claim Claim, result json.RawMessage) error {
	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		q := sqlcdb.New(tx)
		job, err := r.leased(ctx, q, claim, true)
		if err != nil {
			return err
		}
		if job.Kind != KindEcho {
			return errors.New("仅 Echo 作业使用单作业终结入口")
		}
		if err := q.FinishRemoteGenerationJob(ctx, sqlcdb.FinishRemoteGenerationJobParams{
			State:        StateSucceeded,
			ResultJson:   result,
			ErrorCode:    sql.NullString{},
			ErrorMessage: sql.NullString{},
			ID:           job.ID,
		}); err != nil {
			return err
		}
		_, err = q.UpdateGenerationSubmissionState(ctx, sqlcdb.UpdateGenerationSubmissionStateParams{
			State: StateSucceeded,
			ID:    job.SubmissionID,
		})
		return err
	})
}

func (r *Repository) Fail(ctx context.Context, claim Claim, state, code, message string) error {
	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		q := sqlcdb.New(tx)
		job, err := r.leased(ctx, q, claim, true)
		if err != nil {
			return err
		}
		if job.Kind != KindEcho {
			return errors.New("仅 Echo 作业使用单作业终结入口")
		}
		if err := finishJobKeepingResult(ctx, q, job.ID, state, code, message); err != nil {
			return err
		}
		_, err = q.UpdateGenerationSubmissionState(ctx, sqlcdb.UpdateGenerationSubmissionStateParams{
			State: state,
			ID:    job.SubmissionID,
		})
		return err
	})
}

func finishJobKeepingResult(ctx context.Context, q *sqlcdb.Queries, id, state, code, message string) error {
	return q.FinishJobKeepingResult(ctx, sqlcdb.FinishJobKeepingResultParams{
		ID: id, State: state, ErrorCode: sql.NullString{String: code, Valid: code != ""},
		ErrorMessage: sql.NullString{String: message, Valid: message != ""},
	})
}

func (r *Repository) Get(ctx context.Context, id string) (Job, error) {
	row, err := sqlcdb.New(r.db).GetRemoteGenerationJob(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Job{}, apperr.NotFound("远端生成记录不存在")
		}
		return Job{}, err
	}
	sub, err := sqlcdb.New(r.db).GetGenerationSubmissionByID(ctx, row.SubmissionID)
	if err != nil {
		return Job{}, err
	}
	return mapJob(row, sub.Kind), nil
}

func (r *Repository) leased(ctx context.Context, q *sqlcdb.Queries, claim Claim, allowCancel bool) (Job, error) {
	job, _, err := lockExecution(ctx, q, claim, allowCancel)
	return job, err
}

// 用不可变外键定位父行，读取可变状态前依次锁项目、业务任务、受理与作业。
func lockExecution(ctx context.Context, q *sqlcdb.Queries, claim Claim, allowCancel bool) (Job, sqlcdb.AfvGenerationSubmission, error) {
	var sub sqlcdb.AfvGenerationSubmission
	route, err := q.GetJobExecutionRoute(ctx, claim.ID)
	if err != nil {
		return Job{}, sub, err
	}
	if route.Kind == KindImage {
		if route.ProjectID.Valid {
			if _, err := q.LockExecutionProject(ctx, route.ProjectID.Int64); err != nil {
				return Job{}, sub, err
			}
		}
		if _, err := q.LockImageTaskByID(ctx, route.TaskID); err != nil {
			return Job{}, sub, err
		}
	}
	sub, err = q.LockExecutionSubmission(ctx, route.SubmissionID)
	if err != nil {
		return Job{}, sub, err
	}
	job, err := lockLeasedJob(ctx, q, claim, sub.Kind, allowCancel)
	if err == nil && !allowCancel && sub.CancelRequested {
		return Job{}, sub, ErrLeaseLost
	}
	return job, sub, err
}

func lockLeasedJob(ctx context.Context, q *sqlcdb.Queries, claim Claim, kind string, allowCancel bool) (Job, error) {
	row, err := q.SelectLeasedJobForUpdate(ctx, sqlcdb.SelectLeasedJobForUpdateParams{
		ID:              claim.ID,
		OwnerInstanceID: sql.NullString{String: claim.Owner, Valid: true},
		OwnerEpoch:      claim.Epoch,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Job{}, ErrLeaseLost
		}
		return Job{}, err
	}
	job := mapJob(row, kind)
	if !allowCancel && job.CancelRequested {
		return Job{}, ErrLeaseLost
	}
	return job, nil
}

func mapJob(row sqlcdb.AfvRemoteGenerationJob, kind string) Job {
	job := Job{
		Kind:            kind,
		ID:              row.ID,
		SubmissionID:    row.SubmissionID,
		ItemID:          row.ItemID,
		ItemIndex:       row.ItemIndex,
		ModelID:         row.ModelID,
		ActorUserID:     row.ActorUserID,
		State:           row.State,
		Phase:           row.Phase,
		InputJSON:       row.InputJson,
		ResultJSON:      row.ResultJson,
		CancelRequested: row.CancelRequested,
		PermitHeld:      row.PermitHeld,
		OwnerEpoch:      row.OwnerEpoch,
		NextPollAt:      row.NextPollAt,
		DeadlineAt:      row.DeadlineAt,
		PollAttempts:    row.PollAttempts,
		Errors:          row.ConsecutiveErrors,
		Revision:        row.Revision,
	}
	if row.ProjectID.Valid {
		v := row.ProjectID.Int64
		job.ProjectID = &v
	}
	if row.ProviderTaskID.Valid {
		v := row.ProviderTaskID.String
		job.ProviderTaskID = &v
	}
	if row.ActiveAttemptID.Valid {
		v := row.ActiveAttemptID.String
		job.ActiveAttemptID = &v
	}
	if row.OwnerInstanceID.Valid {
		v := row.OwnerInstanceID.String
		job.OwnerInstanceID = &v
	}
	if row.LeaseUntil.Valid {
		v := row.LeaseUntil.Time
		job.LeaseUntil = &v
	}
	if row.ErrorCode.Valid {
		v := row.ErrorCode.String
		job.ErrorCode = &v
	}
	if row.ErrorMessage.Valid {
		v := row.ErrorMessage.String
		job.ErrorMessage = &v
	}
	return job
}
