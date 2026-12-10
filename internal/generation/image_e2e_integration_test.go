package generation_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/auth"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/generation"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/httpapi"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/media"
)

type imageSession struct{ *auth.Service }

func (imageSession) ResolveAccessToken(_ context.Context, token string) (auth.Session, error) {
	if token != "creator" {
		return auth.Session{}, apperr.Unauthorized("会话无效")
	}
	return auth.Session{UserID: 43}, nil
}

type imageE2E struct {
	db     *sql.DB
	repo   *generation.Repository
	worker *generation.Worker
	router http.Handler
	root   string
}

func newImageE2E(t *testing.T, provider http.HandlerFunc) imageE2E {
	t.Helper()
	db := generation.ImageDatabaseForTest(t)
	server := httptest.NewServer(provider)
	t.Cleanup(server.Close)
	root := t.TempDir()
	store := media.NewManagedService(db, root, sha256.Sum256([]byte("storage")), sha256.Sum256([]byte("ticket")))
	opts := generation.ClaimOptions{
		AllowedKinds: []string{generation.KindEcho, generation.KindImage}, MaxUserJobs: 8, MaxProjectJobs: 64,
	}
	repo, err := generation.NewRepositoryWithClaimOptions(db, opts)
	if err != nil {
		t.Fatal(err)
	}
	f := imageE2E{
		db: db, repo: repo, worker: generation.ImageWorkerForTest(db, repo, store), root: root,
		router: httpapi.NewRouter(httpapi.Deps{DB: db, ManagedMedia: store, Auth: imageSession{}, Logger: slog.New(slog.DiscardHandler)}),
	}
	f.exec(t, "UPDATE afv_api_config SET api_url=?,api_key='provider-token',auto_append_v1_path=1 WHERE id=31", server.URL)
	return f
}

func (f imageE2E) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := f.db.ExecContext(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

func (f imageE2E) claim(t *testing.T, owner string) generation.Job {
	t.Helper()
	j, err := f.repo.Claim(t.Context(), owner)
	if err != nil || j == nil || j.Kind != generation.KindImage {
		t.Fatalf("未领到图片作业: %v", err)
	}
	return *j
}

func (f imageE2E) run(t *testing.T, owner string) generation.Job {
	t.Helper()
	j := f.claim(t, owner)
	if err := f.worker.ExecuteForTest(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	return j
}

func (f imageE2E) aggregate(t *testing.T, sub, wantState string, wantStatus, wantCount int) {
	t.Helper()
	var status, count int
	var state string
	err := f.db.QueryRowContext(t.Context(), `SELECT s.state,t.status,t.success_count
 FROM afv_generation_submission s JOIN afv_image_task t ON t.id=s.task_id WHERE s.id=?`, sub).Scan(&state, &status, &count)
	if err != nil || state != wantState || status != wantStatus || count != wantCount {
		t.Fatalf("聚合 state=%s status=%d success_count=%d err=%v", state, status, count, err)
	}
	if j, err := f.repo.Claim(t.Context(), "after-finish"); err != nil || j != nil {
		t.Fatalf("终结后仍可领取或查询失败: %v", err)
	}
}

func fixturePNG(t *testing.T, red uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: red, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func providerJSON(t *testing.T, w http.ResponseWriter, outputs ...map[string]string) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(map[string]any{"data": outputs}); err != nil {
		t.Error(err)
	}
}

func checkImagePost(t *testing.T, r *http.Request, count int) {
	t.Helper()
	var body struct {
		N             int
		Model, Prompt string
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Error(err)
	}
	if r.Method != "POST" || r.URL.Path != "/v1/images/generations" || r.Header.Get("Authorization") != "Bearer provider-token" ||
		body.Model != "image-test" || body.Prompt != "雪山" || body.N != count {
		t.Error("供应商收到的路径、认证或冻结参数错误")
	}
}

func (f imageE2E) readPublished(t *testing.T, sub string, want [][]byte) {
	t.Helper()
	rows, err := f.db.QueryContext(t.Context(), `SELECT i.image_url,i.version FROM afv_image_item i
 JOIN afv_generation_submission s ON s.task_id=i.task_id WHERE s.id=? AND i.status=1 ORDER BY i.id`, sub)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Error(err)
		}
	}()
	var ids []string
	for rows.Next() {
		var ref string
		var version int
		if err := rows.Scan(&ref, &version); err != nil {
			t.Fatal(err)
		}
		id, ok := strings.CutPrefix(ref, "media://")
		if !ok || len(id) != 36 || version != 1 {
			t.Fatal("已发布条目的托管引用或版本无效")
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(ids) != len(want) {
		t.Fatalf("期待 %d 个已发布条目，得到 %d", len(want), len(ids))
	}
	for i, id := range ids {
		req := httptest.NewRequest("POST", "/api/media-resources/"+id+"/access", nil)
		req.Header.Set("Authorization", "Bearer creator")
		out := httptest.NewRecorder()
		f.router.ServeHTTP(out, req)
		var issued struct {
			Code int
			Data media.IssuedAccess
		}
		if err := json.Unmarshal(out.Body.Bytes(), &issued); err != nil {
			t.Fatal(err)
		}
		if out.Code != 200 || issued.Code != 0 || issued.Data.ResourceID != id || !strings.HasPrefix(issued.Data.URL, "/api/media-content/"+id+"?ticket=") {
			t.Fatal("未签发对应资源的访问票据")
		}
		out = httptest.NewRecorder()
		f.router.ServeHTTP(out, httptest.NewRequest("GET", issued.Data.URL, nil))
		if out.Code != 200 || out.Header().Get("Content-Type") != "image/png" || !bytes.Equal(out.Body.Bytes(), want[i]) {
			t.Fatal("凭票据读取的图片与供应商原图不一致")
		}
		var key string
		if err := f.db.QueryRow("SELECT object_key FROM afv_media_blob WHERE resource_id=? AND state='READY'", id).Scan(&key); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(f.root, ".afv-managed", key))
		if err != nil || len(raw) == 0 || bytes.Contains(raw, want[i]) {
			t.Fatalf("落盘密文不符: %v", err)
		}
	}
}

// 一次付费请求产生两个独立的托管资源，访问 API 返回各自的原始字节。
func TestMySQLImageE2EBatch(t *testing.T) {
	first, second := fixturePNG(t, 23), fixturePNG(t, 42)
	var posts, downloads atomic.Int32
	f := newImageE2E(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/generated.png" {
			downloads.Add(1)
			if r.Header.Get("Authorization") != "Bearer provider-token" {
				t.Error("同源下载缺少认证")
			}
			if _, err := w.Write(first); err != nil {
				t.Error(err)
			}
			return
		}
		checkImagePost(t, r, 2)
		posts.Add(1)
		providerJSON(t, w, map[string]string{"url": "http://" + r.Host + "/generated.png"}, map[string]string{"b64_json": base64.StdEncoding.EncodeToString(second)})
	})
	sub := generation.SubmitImageForTest(t, f.db, 2)
	// 通过生产调度循环领取这一批作业；其他故障注入用例单步驱动以控制接管时机。
	ctx, stop := context.WithTimeout(t.Context(), 2*time.Minute)
	done := make(chan error, 1)
	go func() { done <- f.worker.Run(ctx) }()
	defer func() {
		stop()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("停止图片 worker: %v", err)
		}
	}()
	poll := time.NewTicker(200 * time.Millisecond)
	defer poll.Stop()
	for {
		var finished int
		if err := f.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM afv_remote_generation_job WHERE submission_id=? AND phase='FINISHED'", sub).Scan(&finished); err != nil {
			t.Fatal(err)
		}
		if finished == 1 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("图片 worker 未在期限内完成批量任务")
		case <-poll.C:
		}
	}
	f.aggregate(t, sub, generation.StateSucceeded, 2, 2)
	f.readPublished(t, sub, [][]byte{first, second})
	if posts.Load() != 1 || downloads.Load() != 1 {
		t.Fatalf("POST=%d GET=%d", posts.Load(), downloads.Load())
	}
}

func TestMySQLImageE2ESplit(t *testing.T) {
	png := fixturePNG(t, 99)
	var posts atomic.Int32
	f := newImageE2E(t, func(w http.ResponseWriter, r *http.Request) {
		checkImagePost(t, r, 1)
		if posts.Add(1) == 1 {
			providerJSON(t, w, map[string]string{"b64_json": base64.StdEncoding.EncodeToString(png)})
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	})
	f.exec(t, `UPDATE afv_ai_model SET config='{"singleImagePerRequest":true}' WHERE id=33`)
	sub := generation.SubmitImageForTest(t, f.db, 2)
	first := f.run(t, "first")
	second := f.run(t, "second")
	stored, err := f.repo.Get(t.Context(), second.ID)
	if err != nil || first.ID == second.ID || stored.State != generation.StateUnknownSubmission || stored.PermitHeld || posts.Load() != 2 {
		t.Fatalf("拆单未独立结案，POST=%d err=%v", posts.Load(), err)
	}
	f.aggregate(t, sub, generation.StatePartialFailed, 6, 1)
	f.readPublished(t, sub, [][]byte{png})
}

func TestMySQLImageE2EUnknown(t *testing.T) {
	var posts atomic.Int32
	f := newImageE2E(t, func(http.ResponseWriter, *http.Request) { posts.Add(1) })
	sub := generation.SubmitImageForTest(t, f.db, 1)
	job := f.claim(t, "old")
	const attempt = "67acdf38-79f6-48eb-97a7-d654e31c16db"
	if err := f.repo.PrepareAttempt(t.Context(), job.Claim(), attempt, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := f.repo.MarkAttemptSubmitting(t.Context(), job.Claim(), attempt); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "UPDATE afv_remote_generation_job SET lease_until=UTC_TIMESTAMP(6)-INTERVAL 1 SECOND WHERE id=?", job.ID)
	f.run(t, "new")
	stored, err := f.repo.Get(t.Context(), job.ID)
	if err != nil || stored.State != generation.StateUnknownSubmission || posts.Load() != 0 {
		t.Fatalf("无回执恢复发生重提或误判: POST=%d err=%v", posts.Load(), err)
	}
	f.aggregate(t, sub, generation.StateFailed, 3, 0)
}

// 模拟回执已提交，但进程未能推进 INGESTING；随后第一次下载失败，只允许再次 GET。
func TestMySQLImageE2ERecover(t *testing.T) {
	png := fixturePNG(t, 67)
	var posts, downloads atomic.Int32
	f := newImageE2E(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			checkImagePost(t, r, 1)
			posts.Add(1)
			providerJSON(t, w, map[string]string{"url": "http://" + r.Host + "/image"})
			return
		}
		if downloads.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if _, err := w.Write(png); err != nil {
			t.Error(err)
		}
	})
	sub := generation.SubmitImageForTest(t, f.db, 1)
	f.exec(t, "ALTER TABLE afv_remote_generation_job ADD CONSTRAINT test_stop_ingesting CHECK (phase <> 'INGESTING')")
	j := f.claim(t, "before-crash")
	if err := f.worker.ExecuteForTest(t.Context(), j); err == nil {
		t.Fatal("未触发检查点应用故障")
	}
	attempt, err := f.repo.GetActiveAttempt(t.Context(), j.ID)
	if err != nil || !attempt.AcknowledgedAt.Valid || len(attempt.ResultJson) == 0 || posts.Load() != 1 || downloads.Load() != 0 {
		t.Fatalf("故障前未独立保存回执: %v", err)
	}
	f.exec(t, "ALTER TABLE afv_remote_generation_job DROP CHECK test_stop_ingesting")
	f.exec(t, "UPDATE afv_remote_generation_job SET lease_until=UTC_TIMESTAMP(6)-INTERVAL 1 SECOND WHERE id=?", j.ID)
	f.run(t, "after-crash")
	var delay int
	if err := f.db.QueryRow("SELECT TIMESTAMPDIFF(SECOND,updated_at,next_poll_at) FROM afv_remote_generation_job WHERE id=?", j.ID).Scan(&delay); err != nil {
		t.Fatal(err)
	}
	stored, err := f.repo.Get(t.Context(), j.ID)
	if err != nil || stored.State != generation.StateWaiting || stored.Phase != generation.PhaseIngesting || stored.Errors != 1 ||
		stored.PermitHeld || len(stored.ResultJSON) == 0 || delay != 2 || posts.Load() != 1 || downloads.Load() != 1 {
		t.Fatalf("下载退避状态错误: delay=%d POST=%d GET=%d err=%v", delay, posts.Load(), downloads.Load(), err)
	}
	f.exec(t, "UPDATE afv_remote_generation_job SET next_poll_at=UTC_TIMESTAMP(6),deadline_at=UTC_TIMESTAMP(6)-INTERVAL 1 MINUTE WHERE id=?", j.ID)
	f.run(t, "retry-download")
	f.aggregate(t, sub, generation.StateSucceeded, 2, 1)
	f.readPublished(t, sub, [][]byte{png})
	if posts.Load() != 1 || downloads.Load() != 2 {
		t.Fatalf("接管及退避后 POST=%d GET=%d", posts.Load(), downloads.Load())
	}
}

func TestMySQLImageE2EDrift(t *testing.T) {
	var posts atomic.Int32
	f := newImageE2E(t, func(http.ResponseWriter, *http.Request) { posts.Add(1) })
	sub := generation.SubmitImageForTest(t, f.db, 1)
	f.exec(t, "UPDATE afv_api_config SET api_key='rotated' WHERE id=31")
	job := f.run(t, "prepare")
	stored, err := f.repo.Get(t.Context(), job.ID)
	if err != nil || stored.State != generation.StateFailed || stored.ErrorCode == nil || *stored.ErrorCode != "IMAGE_PREPARATION_FAILED" {
		t.Fatalf("配置漂移未在准备阶段终结: %v", err)
	}
	attempt, err := f.repo.GetActiveAttempt(t.Context(), job.ID)
	if err != nil || attempt.SubmittedAt.Valid || posts.Load() != 0 {
		t.Fatalf("配置漂移越过付费边界: POST=%d err=%v", posts.Load(), err)
	}
	f.aggregate(t, sub, generation.StateFailed, 3, 0)
}

// 收到有效回执后，永久内容错误和下载耗尽均保留检查点；多余输出在下载前结案。
func TestMySQLImageE2EIngestFailure(t *testing.T) {
	for _, tc := range []struct {
		name     string
		wantGets int32
	}{
		{"bad-base64", 0}, {"not-image", 0}, {"excess", 0}, {"exhausted", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts, gets atomic.Int32
			f := newImageE2E(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					gets.Add(1)
					w.WriteHeader(503)
					return
				}
				checkImagePost(t, r, 1)
				posts.Add(1)
				link := map[string]string{"url": "http://" + r.Host + "/result"}
				switch tc.name {
				case "bad-base64":
					providerJSON(t, w, map[string]string{"b64_json": "!bad!"})
				case "not-image":
					providerJSON(t, w, map[string]string{"b64_json": "YQ=="})
				case "excess":
					providerJSON(t, w, link, link)
				case "exhausted":
					providerJSON(t, w, link)
				}
			})
			sub := generation.SubmitImageForTest(t, f.db, 1)
			job := f.run(t, "receive")
			if tc.name == "exhausted" {
				f.exec(t, `UPDATE afv_remote_generation_job SET consecutive_errors=8,next_poll_at=UTC_TIMESTAMP(6)
 WHERE id=? AND state='WAITING' AND phase='INGESTING'`, job.ID)
				f.run(t, "last-retry")
			}
			f.aggregate(t, sub, generation.StateFailed, 3, 0)
			stored, err := f.repo.Get(t.Context(), job.ID)
			if err != nil || stored.State != generation.StateFailed || len(stored.ResultJSON) == 0 || stored.PermitHeld ||
				posts.Load() != 1 || gets.Load() != tc.wantGets {
				t.Fatalf("接收失败边界错误: POST=%d GET=%d err=%v", posts.Load(), gets.Load(), err)
			}
		})
	}
}
