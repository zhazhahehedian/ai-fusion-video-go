package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/auth"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/resource"
)

func TestGenerationReadContracts(t *testing.T) {
	router := chi.NewRouter()
	registerGenerationExecutionReads(router, func(_ context.Context, actor int64, publicID string) (*resource.ImageExecutionSummary, error) {
		if actor != 43 {
			t.Fatalf("读执行摘要时的用户 = %d", actor)
		}
		switch publicID {
		case "snow":
			return &resource.ImageExecutionSummary{ID: "submission", State: "QUEUED", CanControl: true}, nil
		case "legacy":
			return nil, apperr.Coded(409, "GENERATION_LEGACY_RECORD", "历史记录")
		default:
			t.Fatalf("错误的公开任务 ID %q", publicID)
			return nil, nil
		}
	})
	for _, tc := range []struct {
		path    string
		session bool
		status  int
		data    string
	}{
		{"/api/generation/executions/scope", true, 200, `{"userId":43,"teamId":null}`},
		{"/api/generation/image/snow/execution", true, 200, `{"id":"submission","state":"QUEUED","cancelRequested":false,"canControl":true}`},
		{"/api/generation/image/legacy/execution", true, 409, `{"errorCode":"GENERATION_LEGACY_RECORD"}`},
		{"/api/generation/executions/scope", false, 401, "null"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.session {
			req = req.WithContext(auth.WithSession(req.Context(), auth.Session{UserID: 43}))
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var result Result
		var want any
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(tc.data), &want); err != nil {
			t.Fatal(err)
		}
		code := tc.status
		if tc.status == 200 {
			code = 0
		}
		if rec.Code != tc.status || result.Code != code || !reflect.DeepEqual(result.Data, want) {
			t.Errorf("%s: HTTP %d %s", tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestGenerationCodedErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{
		{409, "GENERATION_SCOPE_CHANGED"},
		{409, "GENERATION_IDEMPOTENCY_CONFLICT"},
		{409, "GENERATION_PROVIDER_UNAVAILABLE"},
		{400, "MEDIA_STORAGE_CONFIGURATION_INVALID"},
		{400, ""},
	} {
		rec := httptest.NewRecorder()
		err := apperr.Coded(tc.status, tc.code, "测试")
		WriteError(rec, httptest.NewRequest(http.MethodPost, "/", nil), fmt.Errorf("受理: %w", err))
		var body struct {
			Code int
			Msg  string
			Data *struct{ ErrorCode string }
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if rec.Code != tc.status || body.Code != tc.status || body.Msg != "测试" ||
			(tc.code == "") != (body.Data == nil) || (body.Data != nil && body.Data.ErrorCode != tc.code) {
			t.Errorf("%s: HTTP %d %s", tc.code, rec.Code, rec.Body.String())
		}
	}
}
