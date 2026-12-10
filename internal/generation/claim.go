package generation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/sqlcdb"
)

type ClaimOptions struct {
	AllowedKinds   []string
	MaxUserJobs    int64
	MaxProjectJobs int64
}

func DefaultClaimOptions() ClaimOptions {
	return ClaimOptions{AllowedKinds: []string{KindEcho}, MaxUserJobs: MaxUserRemoteJobs, MaxProjectJobs: 64}
}

func NewRepositoryWithClaimOptions(db *sql.DB, opts ClaimOptions) (*Repository, error) {
	if len(opts.AllowedKinds) == 0 || opts.MaxUserJobs < 1 || opts.MaxProjectJobs < 1 {
		return nil, errors.New("领取类别与并发额度必须显式设置为有效值")
	}
	for _, kind := range opts.AllowedKinds {
		if kind != KindEcho && kind != KindImage {
			return nil, fmt.Errorf("不支持领取类别 %q", kind)
		}
	}
	opts.AllowedKinds = slices.Clone(opts.AllowedKinds)
	return &Repository{db: db, options: opts}, nil
}

func (r *Repository) Claim(ctx context.Context, owner string) (*Job, error) {
	// 固定到期边界。远端数据库一页处理超过两秒时也不会重新扫描已推迟的记录。
	cutoff, err := r.Now(ctx)
	if err != nil {
		return nil, err
	}
	for page := 0; page < 8; page++ {
		job, more, err := r.claimPage(ctx, owner, cutoff)
		if err != nil || job != nil || !more {
			return job, err
		}
	}
	return nil, nil
}

func (r *Repository) claimPage(ctx context.Context, owner string, cutoff time.Time) (*Job, bool, error) {
	var claimed *Job
	var more bool
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		q := sqlcdb.New(tx)
		if _, err := q.LockGenerationDispatch(ctx); err != nil {
			return err
		}
		rows, err := q.SelectClaimCandidates(ctx, sqlcdb.SelectClaimCandidatesParams{
			Kinds: r.options.AllowedKinds, Cutoff: cutoff,
		})
		if err != nil {
			return err
		}
		var deferred []string
		capacity := claimCapacity{
			models: make(map[int64]modelCapacity), actors: make(map[int64]bool), projects: make(map[sql.NullInt64]bool),
		}
		for _, c := range rows {
			permit := c.PermitHeld
			if !permit && !c.CancelRequested && c.Phase != PhaseIngesting {
				acquire, deferJob, err := capacity.check(ctx, q, c, r.options)
				if err != nil {
					return err
				}
				if deferJob {
					deferred = append(deferred, c.ID)
					continue
				}
				permit = acquire
			}
			n, err := q.ClaimRemoteGenerationJob(ctx, sqlcdb.ClaimRemoteGenerationJobParams{
				OwnerInstanceID: sql.NullString{String: owner, Valid: true}, PermitHeld: permit, ID: c.ID,
			})
			if err != nil {
				return err
			}
			if n != 1 {
				return fmt.Errorf("领取已锁定的作业 %s 时更新了 %d 行", c.ID, n)
			}
			row, err := q.GetRemoteGenerationJob(ctx, c.ID)
			if err != nil {
				return err
			}
			job := mapJob(row, c.Kind)
			claimed = &job
			break
		}
		more = len(deferred) == 128
		if len(deferred) != 0 {
			return q.DeferJobForCapacity(ctx, deferred)
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return claimed, more, nil
}

// 一页最多发放一个额度。检查结果只在当前 dispatch 锁内复用。
type claimCapacity struct {
	models   map[int64]modelCapacity
	actors   map[int64]bool
	projects map[sql.NullInt64]bool
}

type modelCapacity struct {
	available bool
	full      bool
}

func (p claimCapacity) model(ctx context.Context, q *sqlcdb.Queries, id int64) (modelCapacity, error) {
	if status, ok := p.models[id]; ok {
		return status, nil
	}
	var status modelCapacity
	limit, err := q.GetClaimModelLimit(ctx, id)
	if err == nil {
		held, err := q.CountPermitHeldByModel(ctx, id)
		if err != nil {
			return status, err
		}
		status = modelCapacity{available: true, full: held >= int64(limit.Int32)}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return status, err
	}
	p.models[id] = status
	return status, nil
}

func atCapacity[K comparable](ctx context.Context, checked map[K]bool, key K, limit int64, count func(context.Context, K) (int64, error)) (bool, error) {
	if full, ok := checked[key]; ok {
		return full, nil
	}
	held, err := count(ctx, key)
	if err != nil {
		return false, err
	}
	full := held >= limit
	checked[key] = full
	return full, nil
}

func (p claimCapacity) check(ctx context.Context, q *sqlcdb.Queries, c sqlcdb.SelectClaimCandidatesRow, options ClaimOptions) (acquire, deferJob bool, err error) {
	if c.Kind == KindImage {
		model, err := p.model(ctx, q, c.ModelID)
		if err != nil {
			return false, false, err
		}
		if !model.available || model.full {
			return false, model.full, nil
		}
		if c.ProjectID.Valid {
			full, err := atCapacity(ctx, p.projects, c.ProjectID, options.MaxProjectJobs, q.CountPermitHeldByProject)
			if err != nil || full {
				return false, full, err
			}
		}
	}
	full, err := atCapacity(ctx, p.actors, c.ActorUserID, options.MaxUserJobs, q.CountPermitHeldByActor)
	if err != nil {
		return false, false, err
	}
	return !full, full, nil
}
