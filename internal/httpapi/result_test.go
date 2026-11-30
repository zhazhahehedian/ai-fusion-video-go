package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWriteOKMessageIsSuccess(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteOK(rec, map[string]int{"id": 1})
	if !strings.Contains(rec.Body.String(), `"msg":"success"`) {
		t.Fatalf("body %s", rec.Body.String())
	}
}

func TestLimitRequestBody(t *testing.T) {
	handler := LimitRequestBody(16)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 64)
		_, err := r.Body.Read(buf)
		if err == nil {
			WriteOK(w, nil)
			return
		}
		WriteErr(w, http.StatusBadRequest, 400, "请求体无效")
	}))
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"too-long-for-the-cap"}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
}

// 验证分页参数校验不静默回退、JSON 解码保留 64 位整数精度并拒绝尾部多余内容、Bearer 大小写不敏感。
func TestDecodeJSONQueryIntAndBearer(t *testing.T) {
	reqBad := httptest.NewRequest(http.MethodGet, "/api/project/page?pageNo=abc", nil)
	if _, err := queryInt(reqBad, "pageNo", 1); err == nil {
		t.Fatal("non-integer pageNo must fail")
	}

	reqDefault := httptest.NewRequest(http.MethodGet, "/api/project/page", nil)
	if n, err := queryInt(reqDefault, "pageNo", 1); err != nil || n != 1 {
		t.Fatalf("default pageNo = (%d, %v)", n, err)
	}

	trailing := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"id":1}{"extra":2}`))
	var m map[string]any
	if err := decodeJSON(trailing, &m); err == nil {
		t.Fatal("trailing json must fail")
	}

	bigIntReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"id":9007199254740993}`))
	m = nil
	if err := decodeJSON(bigIntReq, &m); err != nil {
		t.Fatalf("decode big int: %v", err)
	}
	num, ok := m["id"].(json.Number)
	if !ok {
		t.Fatalf("expected json.Number, got %T", m["id"])
	}
	if v, err := num.Int64(); err != nil || v != 9007199254740993 {
		t.Fatalf("precision lost: %d, err=%v", v, err)
	}

	reqBearer := httptest.NewRequest(http.MethodGet, "/api/project/list", nil)
	reqBearer.Header.Set("Authorization", "bearer tok-abc")
	if got := extractAccessToken(reqBearer); got != "tok-abc" {
		t.Fatalf("bearer token = %q", got)
	}
}
