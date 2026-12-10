package media_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/auth"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/httpapi"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/media"
)

// 仅替换登录会话解析。路由、权限、票据、数据库和文件系统均经过生产入口。
type testSessions struct{ *auth.Service }

func (testSessions) ResolveAccessToken(_ context.Context, token string) (auth.Session, error) {
	switch token {
	case "creator":
		return auth.Session{UserID: 43}, nil
	case "other":
		return auth.Session{UserID: 44}, nil
	default:
		return auth.Session{}, apperr.Unauthorized("会话无效")
	}
}

type managedFixture struct {
	db         *sql.DB
	svc        *media.ManagedService
	host, base string
	secret     [32]byte
}

func managedDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("AFV_MYSQL_ADMIN_DSN")
	if dsn == "" {
		dsn = "afvtest:afvtest@tcp(127.0.0.1:3306)/"
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ParseTime, cfg.MultiStatements = true, true
	cfg.Loc = time.UTC
	admin, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := admin.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := admin.PingContext(ctx); err != nil {
		if os.Getenv("AFV_MYSQL_ADMIN_DSN") != "" {
			t.Fatal(err)
		}
		t.Skipf("MySQL 不可用: %v", err)
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "afvit_managed_" + hex.EncodeToString(suffix[:])
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE " + name); err != nil {
			t.Error(err)
		}
	})
	cfg.DBName = name
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	files, err := filepath.Glob("../../db/migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		up, _, _ := strings.Cut(string(body), "-- +goose Down")
		if _, err := db.Exec(up); err != nil {
			t.Fatalf("执行 %s: %v", f, err)
		}
	}
	return db
}

func fixture(t *testing.T) managedFixture {
	t.Helper()
	db := managedDB(t)
	base := t.TempDir()
	secret := sha256.Sum256([]byte("test tickets"))
	svc := media.NewManagedService(db, base, sha256.Sum256([]byte("test storage")), secret)
	server := httptest.NewServer(httpapi.NewRouter(httpapi.Deps{Logger: slog.New(slog.DiscardHandler), DB: db, Auth: testSessions{}, ManagedMedia: svc}))
	t.Cleanup(server.Close)
	f := managedFixture{db, svc, server.URL, base, secret}
	f.exec(t, "INSERT INTO sys_user(id,username,password) VALUES (43,'creator','unused'),(44,'other','unused')")
	return f
}

func (f managedFixture) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := f.db.Exec(statement, args...); err != nil {
		t.Fatal(err)
	}
}

func testPNG(t *testing.T, red uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: red, A: 255})
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func (f managedFixture) ingest(t *testing.T, in media.ImageIntake, data []byte) string {
	t.Helper()
	ref, err := f.svc.IngestImage(t.Context(), in, data)
	if err != nil {
		t.Fatal(err)
	}
	id, ok := strings.CutPrefix(ref, "media://")
	if !ok || len(id) != 36 {
		t.Fatalf("资源引用格式异常: %q", ref)
	}
	return id
}

func (f managedFixture) request(t *testing.T, method, path, session string, status int) (http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, f.host+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if session != "" {
		req.Header.Set("Authorization", "Bearer "+session)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != status {
		t.Fatalf("%s: 状态=%d 期望=%d 正文=%q err=%v", method, resp.StatusCode, status, body, err)
	}
	return resp.Header, body
}

func (f managedFixture) access(t *testing.T, id, actor string) string {
	t.Helper()
	_, body := f.request(t, "POST", "/api/media-resources/"+id+"/access?download=true", actor, 200)
	var res struct {
		Code int                `json:"code"`
		Data media.IssuedAccess `json:"data"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	if res.Code != 0 || res.Data.ResourceID != id || !res.Data.Download || res.Data.ExpiresAt.IsZero() || !strings.HasPrefix(res.Data.URL, "/api/media-content/"+id+"?ticket=") {
		t.Fatalf("访问地址或票据元数据不符: %s", body)
	}
	return res.Data.URL
}

func (f managedFixture) roundTrip(t *testing.T, id string, data []byte) string {
	t.Helper()
	url := f.access(t, id, "creator")
	for _, method := range []string{"GET", "HEAD"} {
		h, b := f.request(t, method, url, "", 200)
		if h.Get("Content-Type") != "image/png" || h.Get("Content-Length") != strconv.Itoa(len(data)) || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") {
			t.Fatalf("%s 响应头不符: %v", method, h)
		}
		if method == "GET" && !bytes.Equal(b, data) || method == "HEAD" && len(b) != 0 {
			t.Fatalf("%s 正文不符", method)
		}
	}
	return url
}

func assertStatus(t *testing.T, err error, status int, code string) {
	t.Helper()
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != status || (code != "" && ae.ErrorCode != code) {
		t.Fatalf("期望 HTTP %d %s，实际 %v", status, code, err)
	}
}

func TestMySQLManagedLocalAccess(t *testing.T) {
	f := fixture(t)
	data := testPNG(t, 30)
	in := media.ImageIntake{UserID: 43, RequestID: "generation:image:1:item-2-image"}
	id := f.ingest(t, in, data)
	f.roundTrip(t, id, data)
	if replay := f.ingest(t, in, data); replay != id {
		t.Fatal("重放创建了新资源")
	}
	_, err := f.svc.IngestImage(t.Context(), in, testPNG(t, 40))
	assertStatus(t, err, 409, "")
	root := t.TempDir()
	f.exec(t, "INSERT INTO afv_storage_config(id,name,type,is_default,base_path) VALUES(7,'旧配置',' local ',1,?)", root)
	in.RequestID = "explicit"
	explicit := f.ingest(t, in, data)
	f.roundTrip(t, explicit, data)
	f.exec(t, "UPDATE afv_storage_config SET is_default=0,status=0 WHERE id=7")
	f.exec(t, "INSERT INTO afv_storage_config(id,name,type,is_default,base_path) VALUES(8,'新配置','local',1,?)", t.TempDir())
	// 重新签发的票据必须仍然读取创建时的根目录，包括配置 0。
	f.roundTrip(t, explicit, data)
	f.roundTrip(t, id, data)
	for _, tc := range []struct {
		id, root string
		config   int64
	}{{id, f.base, 0}, {explicit, root, 7}} {
		var key string
		var configID int64
		if err := f.db.QueryRow("SELECT object_key,storage_config_id FROM afv_media_blob WHERE resource_id=? AND state='READY'", tc.id).Scan(&key, &configID); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(tc.root, ".afv-managed", key)
		raw, err := os.ReadFile(file)
		if err != nil || configID != tc.config || bytes.Contains(raw, data) {
			t.Fatalf("密文或配置 %d 不符: %v", configID, err)
		}
		raw[len(raw)-1] ^= 1
		if err := os.WriteFile(file, raw, 0600); err != nil {
			t.Fatal(err)
		}
		_, body := f.request(t, "GET", f.access(t, tc.id, "creator"), "", 500)
		if bytes.Contains(body, []byte(tc.root)) || bytes.Contains(body, data) {
			t.Fatal("认证失败的响应泄露了存储路径或图片内容")
		}
	}
}

func TestMySQLManagedTakeover(t *testing.T) {
	f := fixture(t)
	in := media.ImageIntake{UserID: 43, RequestID: "takeover"}
	data := testPNG(t, 1)
	id := f.ingest(t, in, data)
	var old string
	if err := f.db.QueryRow("SELECT object_key FROM afv_media_blob WHERE resource_id=?", id).Scan(&old); err != nil {
		t.Fatal(err)
	}
	// 模拟在持久化密文后、提交 READY 之前退出。
	f.exec(t, "UPDATE afv_media_blob SET state='STAGING',stored_bytes=NULL WHERE resource_id=?", id)
	f.exec(t, "UPDATE afv_media_resource SET state='STAGING',lease_until=UTC_TIMESTAMP(6)+INTERVAL 1 MINUTE WHERE id=?", id)
	_, err := f.svc.IngestImage(t.Context(), in, data)
	assertStatus(t, err, 409, "")
	temp := filepath.Join(f.base, ".afv-managed", old+".tmp")
	if err := os.WriteFile(temp, []byte("incomplete"), 0600); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "UPDATE afv_media_resource SET lease_until=UTC_TIMESTAMP(6)-INTERVAL 1 SECOND WHERE id=?", id)
	if f.ingest(t, in, data) != id {
		t.Fatal("接管改变了资源标识")
	}
	for _, p := range []string{temp, filepath.Join(f.base, ".afv-managed", old)} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("旧文件未清理: %v", err)
		}
	}
	var count int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM afv_media_blob WHERE resource_id=? AND
 ((ingest_epoch=1 AND state='PURGED') OR (ingest_epoch=2 AND state='READY'))`, id).Scan(&count); err != nil || count != 2 {
		t.Fatalf("代次=%d err=%v", count, err)
	}
	f.roundTrip(t, id, data)
}

func TestMySQLManagedFailures(t *testing.T) {
	f := fixture(t)
	in := media.ImageIntake{UserID: 43, RequestID: "storage"}
	data := testPNG(t, 2)
	f.exec(t, "INSERT INTO afv_storage_config(id,name,type,is_default,base_path) VALUES(7,'local','local',0,?)", f.base)
	for _, setup := range []string{
		"UPDATE afv_storage_config SET is_default=0",
		"UPDATE afv_storage_config SET is_default=1,type='s3'",
		"UPDATE afv_storage_config SET type='local',base_path=' '",
	} {
		f.exec(t, setup)
		_, err := f.svc.IngestImage(t.Context(), in, data)
		assertStatus(t, err, 400, "MEDIA_STORAGE_CONFIGURATION_INVALID")
	}
	f.exec(t, "UPDATE afv_storage_config SET base_path=?", f.base)
	f.exec(t, "INSERT INTO afv_storage_config(id,name,type,is_default,base_path) VALUES(8,'重复默认项','local',1,?)", f.base)
	_, err := f.svc.IngestImage(t.Context(), in, data)
	assertStatus(t, err, 400, "MEDIA_STORAGE_CONFIGURATION_INVALID")
	f.exec(t, "UPDATE afv_storage_config SET is_default=0 WHERE id=8")
	blocked := filepath.Join(f.base, ".afv-managed")
	if err := os.WriteFile(blocked, []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.IngestImage(t.Context(), in, data); err == nil {
		t.Fatal("落盘失败却返回成功")
	}
	var state string
	if err := f.db.QueryRow("SELECT state FROM afv_media_resource WHERE request_id='storage'").Scan(&state); err != nil || state != "FAILED" {
		t.Fatalf("失败状态=%s err=%v", state, err)
	}
	files, err := os.ReadDir(f.base)
	if err != nil || len(files) != 1 || files[0].Name() != ".afv-managed" {
		t.Fatalf("写失败留下文件: %v %v", files, err)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	f.roundTrip(t, f.ingest(t, in, data), data)
}

func TestMySQLManagedPermissions(t *testing.T) {
	f := fixture(t)
	f.exec(t, "INSERT INTO afv_project(id,name,owner_type,owner_id) VALUES(11,'媒体项目',1,43)")
	project := int64(11)
	data := testPNG(t, 2)
	id := f.ingest(t, media.ImageIntake{UserID: 43, ProjectID: &project, RequestID: "project"}, data)
	personal := f.ingest(t, media.ImageIntake{UserID: 43, RequestID: "personal"}, data)
	url := f.roundTrip(t, id, data)
	f.request(t, "POST", "/api/media-resources/"+personal+"/access", "other", 403)
	f.request(t, "POST", "/api/media-resources/"+id+"/access", "", 401)
	f.request(t, "GET", strings.Replace(url, id, personal, 1), "", 403)
	f.request(t, "GET", url+"x", "", 403)
	// 使用测试密钥签发已过期的同资源票据，经公开 HTTP 入口验证时间边界。
	payload, err := json.Marshal(map[string]any{"resourceId": id, "exp": time.Unix(1, 0).Unix(), "userId": 43, "version": 1})
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, f.secret[:])
	if _, err := mac.Write(payload); err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding
	f.request(t, "GET", "/api/media-content/"+id+"?ticket="+enc.EncodeToString(payload)+"."+enc.EncodeToString(mac.Sum(nil)), "", 403)
	f.exec(t, "UPDATE afv_project SET owner_id=44 WHERE id=11")
	f.request(t, "POST", "/api/media-resources/"+id+"/access", "creator", 403)
	f.request(t, "GET", url, "", 403)
	newURL := f.access(t, id, "other")
	f.request(t, "GET", newURL, "", 200)
	f.exec(t, "UPDATE afv_media_resource SET state='DELETED',version=version+1 WHERE id=?", id)
	f.request(t, "GET", newURL, "", 410)
}

// 加密文件已成功 rename，但 READY 事务失败时，资源与 blob 同步回滚，孤立密文得到清理。
func TestMySQLManagedReadyRollback(t *testing.T) {
	f := fixture(t)
	in := media.ImageIntake{UserID: 43, RequestID: "commit-failure"}
	data := testPNG(t, 3)
	f.exec(t, "ALTER TABLE afv_media_blob ADD CONSTRAINT reject_ready CHECK (state <> 'READY')")
	if _, err := f.svc.IngestImage(t.Context(), in, data); err == nil {
		t.Fatal("READY 写回失败仍返回成功")
	}
	var count int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM afv_media_resource r JOIN afv_media_blob b ON b.resource_id=r.id
 WHERE r.state='FAILED' AND b.state='PURGED'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("失败代次未正确封存: %d %v", count, err)
	}
	files, err := os.ReadDir(filepath.Join(f.base, ".afv-managed"))
	if err != nil || len(files) != 0 {
		t.Fatalf("回滚后仍有文件: %v %v", files, err)
	}
	f.exec(t, "ALTER TABLE afv_media_blob DROP CHECK reject_ready")
	f.roundTrip(t, f.ingest(t, in, data), data)
}
