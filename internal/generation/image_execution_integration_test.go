package generation

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/auth"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/resource"
)

func imageRepository(t *testing.T, db *sql.DB, users, projects int64) *Repository {
	t.Helper()
	opts := ClaimOptions{AllowedKinds: []string{KindEcho, KindImage}, MaxUserJobs: users, MaxProjectJobs: projects}
	r, err := NewRepositoryWithClaimOptions(db, opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func deliverImageEvents(t *testing.T, db *sql.DB) {
	t.Helper()
	outbox := NewOutbox(db, slog.New(slog.DiscardHandler))
	for {
		published, err := outbox.publishOne(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !published {
			return
		}
	}
}

func admitImage(t *testing.T, db *sql.DB, model int64, count int32, project *int64) string {
	t.Helper()
	req := ImageRequest{
		RequestID: newUUID(), ModelID: model, Count: count, Prompt: "雪山",
		Scope: &ImageScope{UserID: 43}, ProjectID: project,
	}
	publicID, err := NewService(db).SubmitImage(t.Context(), auth.Session{UserID: 43}, req)
	if err != nil {
		t.Fatal(err)
	}
	deliverImageEvents(t, db)
	var id string
	if err := db.QueryRow("SELECT id FROM afv_generation_submission WHERE public_task_id=?", publicID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func claimImage(t *testing.T, r *Repository, owner string) Job {
	t.Helper()
	job, err := r.Claim(t.Context(), owner)
	if err != nil || job == nil || job.Kind != KindImage {
		t.Fatalf("领取图片作业: %+v %v", job, err)
	}
	return *job
}

func submitAttempt(t *testing.T, r *Repository, job Job) string {
	t.Helper()
	id := newUUID()
	if err := r.PrepareAttempt(t.Context(), job.Claim(), id, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := r.MarkAttemptSubmitting(t.Context(), job.Claim(), id); err != nil {
		t.Fatal(err)
	}
	return id
}

func checkpointImage(t *testing.T, r *Repository, job Job) {
	t.Helper()
	id := submitAttempt(t, r, job)
	if err := r.RecordAttemptReceipt(t.Context(), id, nil, []byte(`{"checkpoint":true}`)); err != nil {
		t.Fatal(err)
	}
	if err := r.ApplyAttemptReceiptToIngesting(t.Context(), job.Claim(), id); err != nil {
		t.Fatal(err)
	}
}

func assertImageAggregate(t *testing.T, db *sql.DB, id, wantState string, wantStatus, wantCount, wantRevision int) {
	t.Helper()
	var state string
	var status, count, revision, changed int
	err := db.QueryRow(`SELECT s.state,t.status,t.success_count,s.revision,
 (SELECT COUNT(*) FROM afv_async_outbox o WHERE o.aggregate_id=s.id AND o.event_type='GENERATION_CHANGED'
 AND o.event_key=CONCAT('generation:',s.id,':',JSON_UNQUOTE(JSON_EXTRACT(o.payload_json,'$.revision'))))
 FROM afv_generation_submission s JOIN afv_image_task t ON t.id=s.task_id WHERE s.id=?`, id).Scan(&state, &status, &count, &revision, &changed)
	if err != nil || state != wantState || status != wantStatus || count != wantCount || revision != wantRevision || changed != revision-1 {
		t.Fatalf("父单 %s: state=%s status=%d count=%d rev=%d changed=%d err=%v", id, state, status, count, revision, changed, err)
	}
}

func TestMySQLImageClaimQuotas(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		model, user, project int64
	}{
		{"model", 1, 8, 64}, {"actor", 5, 1, 64}, {"project", 5, 8, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := imageTestDB(t)
			project := int64(55)
			imageTestExec(t, db, "INSERT INTO afv_project(id,name,owner_type,owner_id) VALUES(55,'项目',1,43)")
			imageTestExec(t, db, `UPDATE afv_ai_model SET max_concurrency=?,config='{"singleImagePerRequest":true}' WHERE id=33`, tc.model)
			admitImage(t, db, 33, 2, &project)
			type result struct {
				job *Job
				err error
			}
			start, results := make(chan struct{}), make(chan result, 2)
			for i := range 2 {
				repo := imageRepository(t, db, tc.user, tc.project)
				go func() {
					<-start
					job, err := repo.Claim(t.Context(), fmt.Sprint("owner-", i))
					results <- result{job, err}
				}()
			}
			close(start)
			claimed := 0
			for range 2 {
				r := <-results
				if r.err != nil {
					t.Fatal(r.err)
				}
				if r.job != nil {
					if !r.job.PermitHeld {
						t.Fatal("有效模型未占额度")
					}
					claimed++
				}
			}
			var held, deferred int
			if err := db.QueryRow(`SELECT SUM(permit_held),SUM(state='READY' AND next_poll_at>created_at)
 FROM afv_remote_generation_job`).Scan(&held, &deferred); err != nil || claimed != 1 || held != 1 || deferred != 1 {
				t.Fatalf("claimed=%d held=%d deferred=%d err=%v", claimed, held, deferred, err)
			}
		})
	}
}

func TestMySQLImageInvalidModel(t *testing.T) {
	for _, update := range []string{"status=0", "deleted=1", "max_concurrency=0", "model_type=1"} {
		t.Run(update, func(t *testing.T) {
			db := imageTestDB(t)
			id := admitImage(t, db, 33, 1, nil)
			imageTestExec(t, db, "UPDATE afv_ai_model SET "+update+" WHERE id=33")
			r := imageRepository(t, db, 8, 64)
			job := claimImage(t, r, "worker")
			if job.PermitHeld {
				t.Fatal("不可用模型占用额度")
			}
			if err := NewWorker(r, slog.New(slog.DiscardHandler)).execute(t.Context(), job); err != nil {
				t.Fatal(err)
			}
			assertImageAggregate(t, db, id, StateFailed, 3, 0, 2)
		})
	}
}

func TestMySQLImageClaimBeyondFirstPage(t *testing.T) {
	db := imageTestDB(t)
	imageTestExec(t, db, "UPDATE afv_ai_model SET max_concurrency=1 WHERE id=33")
	imageTestExec(t, db, `INSERT INTO afv_ai_model(id,name,code,model_type,api_config_id,multimodal_input_types,multimodal_input_transports,reasoning_effort_levels)
 VALUES(34,'spare','spare',2,31,JSON_ARRAY(),JSON_OBJECT(),JSON_ARRAY())`)
	full := admitImage(t, db, 33, 1, nil)
	r := imageRepository(t, db, 8, 64)
	first := claimImage(t, r, "busy")
	idle := admitImage(t, db, 34, 1, nil)
	// 这批调度夹具只用于领取；固定到期顺序，使空闲模型在第二页。
	imageTestExec(t, db, `INSERT INTO afv_remote_generation_job
 (id,submission_id,item_id,item_index,model_id,actor_user_id,state,phase,input_json,next_poll_at,deadline_at,created_at,updated_at)
 WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<129)
 SELECT UUID(),?,j.item_id,n,33,43,'READY','NEW',j.input_json,UTC_TIMESTAMP(6)-INTERVAL 1 MINUTE,j.deadline_at,j.created_at,j.updated_at
 FROM seq JOIN afv_remote_generation_job j ON j.id=?`, full, first.ID)
	job := claimImage(t, r, "idle-worker")
	if job.SubmissionID != idle || !job.PermitHeld {
		t.Fatalf("空闲模型未被领取: %+v", job)
	}
}

func TestMySQLImageBatchResults(t *testing.T) {
	for _, tc := range []struct {
		name          string
		urls          []ImageItemOutput
		state, code   string
		status, count int
	}{
		{"all", []ImageItemOutput{{"one"}, {"two"}}, StateSucceeded, "", 2, 2},
		{"short", []ImageItemOutput{{"one"}}, StatePartialFailed, "PROVIDER_OUTPUTS_MISSING", 6, 1},
		{"excess", []ImageItemOutput{{"one"}, {"two"}, {"three"}}, StateFailed, "PROVIDER_OUTPUTS_EXCESS", 3, 0},
		{"empty", nil, StateFailed, "PROVIDER_OUTPUTS_MISSING", 3, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := imageTestDB(t)
			id := admitImage(t, db, 33, 2, nil)
			r := imageRepository(t, db, 8, 64)
			job := claimImage(t, r, "worker")
			if err := r.StartImageJob(t.Context(), job.Claim()); err != nil {
				t.Fatal(err)
			}
			assertImageAggregate(t, db, id, StateRunning, 1, 0, 2)
			checkpointImage(t, r, job)
			if err := r.PublishImageJobResults(t.Context(), job.Claim(), tc.urls); err != nil {
				t.Fatal(err)
			}
			assertImageAggregate(t, db, id, tc.state, tc.status, tc.count, 3)
			assertItemVersions(t, db, id, 1, 1)
			deliverImageEvents(t, db)
			stored, err := r.Get(t.Context(), job.ID)
			if err != nil || stored.State != tc.state || stored.Phase != PhaseFinished || stored.PermitHeld || stored.ResultJSON == nil {
				t.Fatalf("投递后作业: %+v %v", stored, err)
			}
			if tc.code != "" && (stored.ErrorCode == nil || *stored.ErrorCode != tc.code) {
				t.Fatalf("作业错误码: %+v", stored)
			}
			var delivered, correct int
			if err := db.QueryRow("SELECT COUNT(*) FROM afv_async_outbox WHERE aggregate_id=? AND state='DELIVERED'", id).Scan(&delivered); err != nil || delivered != 3 {
				t.Fatalf("已投递=%d err=%v", delivered, err)
			}
			if err := db.QueryRow(`SELECT COUNT(*) FROM afv_image_item WHERE
 (status=1 AND image_url IN ('one','two') AND error_msg IS NULL) OR
 (status=2 AND image_url IS NULL AND error_msg=?)`, stored.ErrorMessage).Scan(&correct); err != nil || correct != 2 {
				t.Fatalf("条目写回: %d err=%v", correct, err)
			}
		})
	}
}

func TestMySQLImageSplitAggregation(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprint(reverse), func(t *testing.T) {
			db := imageTestDB(t)
			imageTestExec(t, db, `UPDATE afv_ai_model SET config='{"singleImagePerRequest":true}' WHERE id=33`)
			id := admitImage(t, db, 33, 2, nil)
			r := imageRepository(t, db, 8, 64)
			jobs := []Job{claimImage(t, r, "a"), claimImage(t, r, "b")}
			if (jobs[0].ItemIndex > jobs[1].ItemIndex) != reverse {
				slices.Reverse(jobs)
			}
			for i, job := range jobs {
				if err := r.StartImageJob(t.Context(), job.Claim()); err != nil {
					t.Fatal(err)
				}
				if job.ItemIndex == 0 {
					checkpointImage(t, r, job)
					if err := r.PublishImageJobResults(t.Context(), job.Claim(), []ImageItemOutput{{"one"}}); err != nil {
						t.Fatal(err)
					}
				} else if err := r.FailImageJob(t.Context(), job.Claim(), StateFailed, "TEST", "拆单失败"); err != nil {
					t.Fatal(err)
				}
				if i == 0 {
					success := 0
					if job.ItemIndex == 0 {
						success = 1
					}
					assertImageAggregate(t, db, id, StateRunning, 1, success, 3)
				}
			}
			assertImageAggregate(t, db, id, StatePartialFailed, 6, 1, 5)
			var correct int
			if err := db.QueryRow(`SELECT COUNT(*) FROM afv_image_item i JOIN afv_remote_generation_job j ON j.item_id=i.id
 JOIN afv_image_task t ON t.id=i.task_id WHERE t.error_msg='拆单失败' AND
 ((j.item_index=0 AND i.status=1 AND i.image_url='one') OR (j.item_index=1 AND i.status=2 AND i.error_msg='拆单失败'))`).Scan(&correct); err != nil || correct != 2 {
				t.Fatalf("拆单结果=%d err=%v", correct, err)
			}
		})
	}
}

// 提交意图与回执独立持久化；迟到回执不授予旧 owner 状态写权限。
func TestMySQLImageAttemptRecovery(t *testing.T) {
	db := imageTestDB(t)
	ctx := t.Context()
	r := imageRepository(t, db, 8, 64)
	unknown := admitImage(t, db, 33, 1, nil)
	job := claimImage(t, r, "first")
	attempt := submitAttempt(t, r, job)
	saved, err := r.GetActiveAttempt(ctx, job.ID)
	if err != nil || saved.ID != attempt || !saved.SubmittedAt.Valid || saved.AcknowledgedAt.Valid || saved.ProviderTaskID.Valid || saved.ResultJson != nil {
		t.Fatalf("提交边界: %+v %v", saved, err)
	}
	if err := r.MarkAttemptSubmitting(ctx, job.Claim(), attempt); !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("重复跨过付费边界: %v", err)
	}
	if err := r.ApplyAttemptReceiptToIngesting(ctx, job.Claim(), attempt); !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("应用未确认回执: %v", err)
	}
	if err := r.FailImageJob(ctx, job.Claim(), StateUnknownSubmission, "UNKNOWN_SUBMISSION", "提交结果未知"); err != nil {
		t.Fatal(err)
	}
	assertImageAggregate(t, db, unknown, StateFailed, 3, 0, 2)
	stored, err := r.Get(ctx, job.ID)
	if err != nil || stored.State != StateUnknownSubmission || stored.PermitHeld {
		t.Fatalf("未知提交子作业: %+v %v", stored, err)
	}

	late := admitImage(t, db, 33, 1, nil)
	job = claimImage(t, r, "old")
	attempt = submitAttempt(t, r, job)
	imageTestExec(t, db, "UPDATE afv_remote_generation_job SET lease_until=UTC_TIMESTAMP(6)-INTERVAL 1 SECOND WHERE id=?", job.ID)
	if err := r.RecordAttemptReceipt(ctx, attempt, nil, []byte(`{"a":1,"b":2}`)); err != nil {
		t.Fatal(err)
	}
	if err := r.RecordAttemptReceipt(ctx, attempt, nil, []byte(`{ "b":2, "a":1 }`)); err != nil {
		t.Fatalf("回执重放: %v", err)
	}
	if err := r.RecordAttemptReceipt(ctx, attempt, nil, []byte(`{"b":3}`)); !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("不同回执: %v", err)
	}
	for _, call := range []func() error{
		func() error { return r.ApplyAttemptReceiptToIngesting(ctx, job.Claim(), attempt) },
		func() error { return r.PublishImageJobResults(ctx, job.Claim(), []ImageItemOutput{{"old"}}) },
	} {
		if err := call(); !errors.Is(err, ErrLeaseLost) {
			t.Fatalf("旧租约写回: %v", err)
		}
	}
	current := claimImage(t, r, "new")
	if current.ID != job.ID || current.Phase != PhaseSubmitting || current.OwnerEpoch <= job.OwnerEpoch || current.ResultJSON != nil {
		t.Fatalf("接管时的作业: %+v", current)
	}
	saved, err = r.GetActiveAttempt(ctx, current.ID)
	if err != nil || !saved.AcknowledgedAt.Valid || saved.ProviderTaskID.Valid || saved.ResultJson == nil {
		t.Fatalf("迟到回执: %+v %v", saved, err)
	}
	if err := r.ApplyAttemptReceiptToIngesting(ctx, current.Claim(), saved.ID); err != nil {
		t.Fatal(err)
	}
	stored, err = r.Get(ctx, current.ID)
	if err != nil || stored.Phase != PhaseIngesting || stored.PermitHeld || stored.ResultJSON == nil {
		t.Fatalf("恢复检查点: %+v %v", stored, err)
	}
	if err := r.PublishImageJobResults(ctx, current.Claim(), []ImageItemOutput{{"restored"}}); err != nil {
		t.Fatal(err)
	}
	assertImageAggregate(t, db, late, StateSucceeded, 2, 1, 2)
}

func TestMySQLImageAsyncReceipt(t *testing.T) {
	db := imageTestDB(t)
	r := imageRepository(t, db, 8, 64)
	admitImage(t, db, 33, 1, nil)
	job := claimImage(t, r, "async")
	id := submitAttempt(t, r, job)
	provider := "Remote-1"
	for range 2 {
		if err := r.RecordAttemptReceipt(t.Context(), id, &provider, nil); err != nil {
			t.Fatal(err)
		}
	}
	provider = "remote-1"
	if err := r.RecordAttemptReceipt(t.Context(), id, &provider, nil); !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("不同供应商标识: %v", err)
	}
	if err := r.ApplyAttemptReceiptToIngesting(t.Context(), job.Claim(), id); !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("仅有远程任务标识不能直接发布: %v", err)
	}
}

func TestMySQLImageExecutionIdentity(t *testing.T) {
	db := imageTestDB(t)
	id := admitImage(t, db, 33, 1, nil)
	r := imageRepository(t, db, 8, 64)
	for _, tc := range []struct {
		status, deleted int
		permitted       bool
	}{{1, 0, true}, {0, 0, false}, {1, 1, false}} {
		imageTestExec(t, db, "UPDATE sys_user SET status=?,deleted=? WHERE id=43", tc.status, tc.deleted)
		got, err := r.ExecutionPermitted(t.Context(), id)
		if err != nil || got != tc.permitted {
			t.Fatalf("用户状态 %+v: permitted=%v err=%v", tc, got, err)
		}
	}
}

func TestMySQLImageAggregateRollback(t *testing.T) {
	db := imageTestDB(t)
	r := imageRepository(t, db, 8, 64)
	id := admitImage(t, db, 33, 2, nil)
	job := claimImage(t, r, "worker")
	if err := r.StartImageJob(t.Context(), job.Claim()); err != nil {
		t.Fatal(err)
	}
	checkpointImage(t, r, job)
	imageTestExec(t, db, `CREATE TRIGGER reject_changed BEFORE INSERT ON afv_async_outbox FOR EACH ROW
 SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='aggregate rollback'`)
	if err := r.PublishImageJobResults(t.Context(), job.Claim(), []ImageItemOutput{{"one"}}); err == nil {
		t.Fatal("outbox 写入失败仍然发布")
	}
	assertImageAggregate(t, db, id, StateRunning, 1, 0, 2)
	var pending int
	if err := db.QueryRow("SELECT COUNT(*) FROM afv_image_item WHERE status=0 AND image_url IS NULL AND error_msg IS NULL").Scan(&pending); err != nil || pending != 2 {
		t.Fatalf("回滚后待处理条目=%d err=%v", pending, err)
	}
	stored, err := r.Get(t.Context(), job.ID)
	if err != nil || stored.State != StateRunning || stored.Phase != PhaseIngesting || stored.ResultJSON == nil {
		t.Fatalf("回滚后检查点: %+v %v", stored, err)
	}
	imageTestExec(t, db, "DROP TRIGGER reject_changed")
	if err := r.PublishImageJobResults(t.Context(), job.Claim(), []ImageItemOutput{{"one"}, {"two"}}); err != nil {
		t.Fatal(err)
	}
	assertImageAggregate(t, db, id, StateSucceeded, 2, 2, 3)
}

// 并行完成兄弟作业时，每次提交独占父行，最终版本和稳定错误顺序可预测。
func TestMySQLImageConcurrentFinish(t *testing.T) {
	db := imageTestDB(t)
	imageTestExec(t, db, `UPDATE afv_ai_model SET config='{"singleImagePerRequest":true}' WHERE id=33`)
	id := admitImage(t, db, 33, 2, nil)
	r := imageRepository(t, db, 8, 64)
	jobs := []Job{claimImage(t, r, "a"), claimImage(t, r, "b")}
	start, errs := make(chan struct{}), make(chan error, 2)
	for _, job := range jobs {
		go func() {
			<-start
			errs <- r.FailImageJob(t.Context(), job.Claim(), StateFailed, "TEST", fmt.Sprintf("错误%d", job.ItemIndex))
		}()
	}
	close(start)
	for range jobs {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	assertImageAggregate(t, db, id, StateFailed, 3, 0, 3)
	var message string
	if err := db.QueryRow("SELECT error_msg FROM afv_image_task").Scan(&message); err != nil || message != "错误0" {
		t.Fatalf("稳定错误=%q err=%v", message, err)
	}
}

func TestMySQLImageCancellationBoundary(t *testing.T) {
	db := imageTestDB(t)
	r := imageRepository(t, db, 8, 64)
	id := admitImage(t, db, 33, 2, nil)
	job := claimImage(t, r, "a")
	ctx := t.Context()
	// 显式开启图片领取也不能使模拟执行器接手真实图片请求。
	if err := NewWorker(r, slog.New(slog.DiscardHandler)).execute(ctx, job); err == nil {
		t.Fatal("未注册的执行器必须明确返回错误")
	}
	attempt := newUUID()
	if err := r.PrepareAttempt(ctx, job.Claim(), attempt, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.MarkAttemptSubmitting(ctx, job.Claim(), newUUID()); !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("不匹配的 active attempt: %v", err)
	}
	imageTestExec(t, db, "UPDATE afv_generation_submission SET cancel_requested=TRUE WHERE id=?", id)
	if err := r.MarkAttemptSubmitting(ctx, job.Claim(), attempt); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("取消后跨过付费边界: %v", err)
	}
	saved, err := r.GetActiveAttempt(ctx, job.ID)
	if err != nil || saved.SubmittedAt.Valid {
		t.Fatalf("错误的提交意图: %+v %v", saved, err)
	}
	// 已有业务结果属于用户；结案只更新本作业仍待处理的条目。
	imageTestExec(t, db, "UPDATE afv_image_item SET status=1,image_url='kept',version=7 WHERE id=?", job.ItemID)
	imageTestExec(t, db, "UPDATE afv_image_item SET version=3 WHERE status=0")
	imageTestExec(t, db, "UPDATE afv_remote_generation_job SET result_json=JSON_OBJECT('checkpoint',1) WHERE id=?", job.ID)
	if err := r.FailImageJob(ctx, job.Claim(), StateCancelled, "CANCELLED", "已取消"); err != nil {
		t.Fatal(err)
	}
	assertImageAggregate(t, db, id, StateCancelled, 4, 1, 2)
	assertItemVersions(t, db, id, 7, 4)
	var kept int
	if err := db.QueryRow("SELECT COUNT(*) FROM afv_image_item WHERE id=? AND status=1 AND image_url='kept' AND error_msg IS NULL", job.ItemID).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("已发布条目被覆盖: %d %v", kept, err)
	}
	stored, err := r.Get(ctx, job.ID)
	if err != nil || stored.ResultJSON == nil || stored.PermitHeld {
		t.Fatalf("取消后作业: %+v %v", stored, err)
	}
}

func assertItemVersions(t *testing.T, db *sql.DB, submission string, want ...int32) {
	t.Helper()
	var task int64
	if err := db.QueryRow("SELECT task_id FROM afv_generation_submission WHERE id=?", submission).Scan(&task); err != nil {
		t.Fatal(err)
	}
	items, err := resource.NewContentQuery(db).ImageItems(t.Context(), 43, task)
	if err != nil || len(items) != len(want) {
		t.Fatalf("条目数=%d err=%v", len(items), err)
	}
	for i, item := range items {
		if item["version"] != want[i] {
			t.Fatalf("条目 %d 版本=%v，预期 %d", i, item["version"], want[i])
		}
	}
}
