package generation

import (
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"testing"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/auth"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/resource"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/resource/handlers"
)

func imageTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db := testMySQL(t)
	for _, file := range []string{"00001_sys_user_and_project.sql", "00002_resource_command_and_script.sql", "00006_storyboard_asset_tasks.sql", "00007_generation_configuration.sql", "00008_managed_media_and_item_version.sql"} {
		if err := applyGooseUp(db, "../../db/migrations/"+file); err != nil {
			t.Fatal(err)
		}
	}
	_, err := db.Exec(`INSERT INTO sys_user(id,username,password) VALUES (43,'image-test','unused'),(44,'project-owner','unused');
 INSERT INTO afv_api_config(id,name,image_protocol) VALUES(31,'test','openai');
 INSERT INTO afv_ai_model(id,name,code,model_type,api_config_id,multimodal_input_types,multimodal_input_transports,reasoning_effort_levels)
 VALUES(33,'test','image-test',2,31,JSON_ARRAY(),JSON_OBJECT(),JSON_ARRAY());`)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// 并发重放只创建一批图片条目；投递后 Echo worker 必须跳过真实图片作业。
func TestMySQLImageAdmission(t *testing.T) {
	db := imageTestDB(t)
	ctx := t.Context()
	svc := NewService(db)
	actor := auth.Session{UserID: 43}
	req := ImageRequest{RequestID: "image-1", Scope: &ImageScope{UserID: 43}, ModelID: 33, Prompt: "雪山", Count: 2}
	var ids [6]string
	var errs [6]error
	var group sync.WaitGroup
	for i := range ids {
		group.Add(1)
		go func() { defer group.Done(); ids[i], errs[i] = svc.SubmitImage(ctx, actor, req) }()
	}
	group.Wait()
	for i := range ids {
		if errs[i] != nil || ids[i] == "" || ids[i] != ids[0] {
			t.Fatalf("重放 %d: id=%q, err=%v", i, ids[i], errs[i])
		}
	}
	req.RequestID = "IMAGE-1"
	replayed, err := svc.SubmitImage(ctx, actor, req)
	if err != nil || replayed != ids[0] {
		t.Fatalf("大小写重放: id=%s err=%v", replayed, err)
	}
	req.Count = 0
	_, err = svc.SubmitImage(ctx, actor, req)
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != 409 || ae.ErrorCode != "GENERATION_IDEMPOTENCY_CONFLICT" {
		t.Fatalf("同键异参: %v", err)
	}
	assertCount(t, db, "afv_image_task", 1)
	assertCount(t, db, "afv_image_item", 2)
	assertCount(t, db, "afv_generation_submission", 1)
	assertCount(t, db, "afv_remote_generation_job", 1)
	assertCount(t, db, "afv_async_outbox", 1)
	ob := NewOutbox(db, slog.New(slog.DiscardHandler))
	if published, err := ob.publishOne(ctx); err != nil || !published {
		t.Fatalf("图片受理事件投递: %v, %v", published, err)
	}
	var state string
	var matched int
	if err := db.QueryRow(`SELECT j.state, COUNT(i.id) FROM afv_remote_generation_job j
 JOIN afv_generation_submission s ON s.id=j.submission_id
 JOIN afv_image_item i ON i.task_id=s.task_id AND i.status=0
 AND JSON_CONTAINS(j.input_json,CAST(i.id AS JSON),'$._resultItemIds')
 WHERE s.public_task_id=? GROUP BY j.id`, ids[0]).Scan(&state, &matched); err != nil {
		t.Fatal(err)
	}
	if state != StateReady || matched != 2 {
		t.Fatalf("图片作业状态 %s, 已关联条目 %d", state, matched)
	}
	job, err := NewRepository(db).Claim(ctx, "echo-test")
	if err != nil || job != nil {
		t.Fatalf("Echo 应跳过图片作业: job=%v err=%v", job, err)
	}

	// 注入条目写入失败，验证任务、受理、条目、作业和 outbox 共享回滚边界。
	if _, err := db.Exec(`CREATE TRIGGER reject_image BEFORE INSERT ON afv_image_item FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='forced failure'`); err != nil {
		t.Fatal(err)
	}
	req.RequestID = "rollback"
	req.Count = 2
	if _, err := svc.SubmitImage(ctx, actor, req); err == nil {
		t.Fatal("条目写入失败仍受理")
	}
	assertCount(t, db, "afv_image_task", 1)
	assertCount(t, db, "afv_generation_submission", 1)
	assertCount(t, db, "afv_async_outbox", 1)
}

func imageTestExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func requireImageError(t *testing.T, err error, status int, code string) {
	t.Helper()
	var business *apperr.Error
	if !errors.As(err, &business) || business.HTTPStatus != status || business.ErrorCode != code {
		t.Fatalf("want HTTP %d %s, got %v", status, code, err)
	}
}

// 同一组固定条目随模型拆单；任务提交后只能由执行链修改，读取和删除遵循实时项目归属。
func TestMySQLImageTaskLifecycleAccess(t *testing.T) {
	db := imageTestDB(t)
	ctx := t.Context()
	const actor, nextOwner int64 = 43, 44
	project := int64(55)
	imageTestExec(t, db, `INSERT INTO afv_project(id,name,owner_type,owner_id) VALUES(?, '测试项目', 1, ?)`, project, actor)
	imageTestExec(t, db, `UPDATE afv_ai_model SET config='{"singleImagePerRequest":null,"disableBatchCount":1}' WHERE id=33`)
	svc := NewService(db)
	req := ImageRequest{
		RequestID: "split", Scope: &ImageScope{UserID: actor}, ModelID: 33,
		ProjectID: &project, Prompt: "雪山", Count: 2, RefImageURLs: "[ ]",
	}
	publicID, err := svc.SubmitImage(ctx, auth.Session{UserID: actor}, req)
	if err != nil {
		t.Fatal(err)
	}
	reads := resource.NewContentQuery(db)
	task, err := reads.ImageTask(ctx, actor, publicID)
	if err != nil {
		t.Fatal(err)
	}
	taskID := task["id"].(int64)
	summary := task["execution"].(*resource.ImageExecutionSummary)
	if task["refImageUrls"] != "[]" || !summary.CanControl || summary.State != StateQueued {
		t.Fatalf("受理结果: %+v %+v", task, summary)
	}
	var jobs, distinctItems, indexed int
	if err := db.QueryRow(`SELECT COUNT(*), COUNT(DISTINCT j.item_id), COUNT(DISTINCT j.item_index)
 FROM afv_remote_generation_job j JOIN afv_image_item i ON i.id=j.item_id
 WHERE j.submission_id=? AND i.task_id=? AND j.item_index IN (0,1)
 AND JSON_LENGTH(j.input_json,'$._resultItemIds')=1
 AND JSON_EXTRACT(j.input_json,'$._resultItemIds[0]')=j.item_id
 AND JSON_EXTRACT(j.input_json,'$.count')=1`, summary.ID, taskID).Scan(&jobs, &distinctItems, &indexed); err != nil {
		t.Fatal(err)
	}
	if jobs != 2 || distinctItems != 2 || indexed != 2 {
		t.Fatalf("拆单: jobs=%d items=%d indexes=%d", jobs, distinctItems, indexed)
	}
	registry, err := resource.NewRegistry(handlers.ImageTaskPatch{})
	if err != nil {
		t.Fatal(err)
	}
	commands := resource.NewService(db, registry)
	_, err = commands.Execute(ctx, resource.PatchCommand{
		ReqID: "change", ResType: resource.TypeImageTask, ID: taskID, Version: 0,
		Patch: map[string]any{"status": 2},
	}, resource.Context{ActorUserID: actor})
	requireImageError(t, err, 409, "")

	// 模拟已有任务行与子作业状态不同步，删除仍须以真实执行状态和额度为准。
	imageTestExec(t, db, "UPDATE afv_image_task SET status=2 WHERE id=?", taskID)
	requireImageError(t, reads.DeleteImageTask(ctx, actor, taskID), 409, "")
	imageTestExec(t, db, "UPDATE afv_remote_generation_job SET state='UNKNOWN_SUBMISSION', phase='FINISHED', permit_held=TRUE, result_json=JSON_OBJECT('private',1) WHERE submission_id=?", summary.ID)
	requireImageError(t, reads.DeleteImageTask(ctx, actor, taskID), 409, "")
	imageTestExec(t, db, "UPDATE afv_project SET owner_id=? WHERE id=?", nextOwner, project)
	_, err = reads.ImageTask(ctx, actor, publicID)
	requireImageError(t, err, 403, "")
	_, err = reads.ImageItems(ctx, actor, taskID)
	requireImageError(t, err, 403, "")
	_, err = reads.ImageExecution(ctx, actor, publicID)
	requireImageError(t, err, 403, "")
	_, err = svc.GetSubmission(ctx, actor, summary.ID)
	requireImageError(t, err, 403, "")
	_, err = svc.SubmitImage(ctx, auth.Session{UserID: actor}, req)
	requireImageError(t, err, 403, "")
	requireImageError(t, reads.DeleteImageTask(ctx, actor, taskID), 403, "")
	for _, tc := range []struct{ user, total int64 }{{actor, 0}, {nextOwner, 1}} {
		page, err := reads.ImageTaskPage(ctx, tc.user, 1, 10)
		if err != nil {
			t.Fatal(err)
		}
		list := page["list"].([]map[string]any)
		if page["total"] != tc.total || int64(len(list)) != tc.total {
			t.Fatalf("user=%d page=%+v", tc.user, page)
		}
		if len(list) == 1 {
			e := list[0]["execution"].(*resource.ImageExecutionSummary)
			if e.ID != summary.ID || e.CanControl {
				t.Fatalf("新项目所有者的执行摘要: %+v", e)
			}
		}
	}
	view, err := svc.GetSubmission(ctx, nextOwner, summary.ID)
	if err != nil || len(view.Jobs) != 2 {
		t.Fatalf("新项目所有者读取受理记录: %+v %v", view, err)
	}
	for _, job := range view.Jobs {
		if job.ResultJSON != nil {
			t.Fatal("客户端收到了供应商原始结果")
		}
	}
	imageTestExec(t, db, `UPDATE afv_remote_generation_job SET input_json=JSON_OBJECT('prompt', JSON_ARRAY()) WHERE submission_id=? AND item_index=0`, summary.ID)
	if _, err := svc.GetSubmission(ctx, nextOwner, summary.ID); err == nil {
		t.Fatal("错误类型的持久化 prompt 应使查询失败")
	}
	imageTestExec(t, db, "UPDATE afv_remote_generation_job SET permit_held=FALSE WHERE submission_id=?", summary.ID)
	if err := reads.DeleteImageTask(ctx, nextOwner, taskID); err != nil {
		t.Fatal(err)
	}
	_, err = svc.GetSubmission(ctx, nextOwner, summary.ID)
	requireImageError(t, err, 404, "")
}

// 项目视频随当前所有者转移，个人视频仍由原发起人可见。
func TestMySQLVideoProjectTaskVisibility(t *testing.T) {
	db := imageTestDB(t)
	ctx := t.Context()
	imageTestExec(t, db, "INSERT INTO afv_project(id,name,owner_type,owner_id) VALUES(55,'测试项目',1,44)")
	imageTestExec(t, db, `INSERT INTO afv_video_task(id,task_id,user_id,project_id,status,create_time,update_time)
 VALUES (101,'project-video',43,55,2,UTC_TIMESTAMP(),UTC_TIMESTAMP()),(102,'personal-video',43,NULL,2,UTC_TIMESTAMP(),UTC_TIMESTAMP())`)
	reads := resource.NewContentQuery(db)
	for _, tc := range []struct{ user, visible int64 }{{43, 102}, {44, 101}} {
		page, err := reads.VideoTaskPage(ctx, tc.user, 1, 10)
		if err != nil {
			t.Fatal(err)
		}
		list := page["list"].([]map[string]any)
		if page["total"] != int64(1) || len(list) != 1 || list[0]["id"] != tc.visible {
			t.Fatalf("user=%d page=%+v", tc.user, page)
		}
	}
	requireImageError(t, reads.DeleteVideoTask(ctx, 43, 101), 403, "")
	if err := reads.DeleteVideoTask(ctx, 44, 101); err != nil {
		t.Fatal(err)
	}
}

func TestMySQLImageAdmissionErrors(t *testing.T) {
	db := imageTestDB(t)
	svc := NewService(db)
	req := ImageRequest{RequestID: "errors", Scope: &ImageScope{UserID: 43}, ModelID: 33, Prompt: "雪山", Count: 1}
	_, err := svc.SubmitImage(t.Context(), auth.Session{UserID: 44}, req)
	requireImageError(t, err, 409, "GENERATION_SCOPE_CHANGED")
	for _, tc := range []struct {
		setup  string
		status int
		code   string
	}{
		{"UPDATE afv_ai_model SET model_type=1 WHERE id=33", 400, ""},
		{"UPDATE afv_ai_model SET model_type=2 WHERE id=33; UPDATE afv_api_config SET status=0 WHERE id=31", 409, "GENERATION_PROVIDER_UNAVAILABLE"},
		{"UPDATE afv_api_config SET status=1, deleted=1 WHERE id=31", 409, "GENERATION_PROVIDER_UNAVAILABLE"},
		{"UPDATE afv_api_config SET deleted=0 WHERE id=31; INSERT INTO afv_storage_config(name,type,is_default) VALUES('test','local',0)", 400, "MEDIA_STORAGE_CONFIGURATION_INVALID"},
	} {
		imageTestExec(t, db, tc.setup)
		_, err := svc.SubmitImage(t.Context(), auth.Session{UserID: 43}, req)
		requireImageError(t, err, tc.status, tc.code)
	}
	imageTestExec(t, db, "UPDATE afv_storage_config SET is_default=1, type=' local ', base_path='/data'; UPDATE afv_ai_model SET config='  ' WHERE id=33")
	if _, err := svc.SubmitImage(t.Context(), auth.Session{UserID: 43}, req); err != nil {
		t.Fatal(err)
	}
}
