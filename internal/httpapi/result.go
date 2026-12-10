package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/logging"
)

// decodeJSON preserves exact int64 precision in map[string]any via UseNumber and rejects trailing tokens.
func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return apperr.BadRequest("请求体无效")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return apperr.BadRequest("请求体无效")
	}
	return nil
}

// Result mirrors Java CommonResult: {code, msg, data}, code 0 = success.
type Result struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data any    `json:"data"`
}

func WriteOK(w http.ResponseWriter, data any) {
	write(w, http.StatusOK, Result{Code: 0, Msg: "success", Data: data})
}

func WriteErr(w http.ResponseWriter, httpStatus int, code int, msg string) {
	write(w, httpStatus, Result{Code: code, Msg: msg, Data: nil})
}

func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		body := Result{Code: ae.Code, Msg: ae.Msg}
		if ae.ErrorCode != "" {
			body.Data = map[string]string{"errorCode": ae.ErrorCode}
		}
		write(w, ae.HTTPStatus, body)
		return
	}
	logging.From(r.Context()).ErrorContext(r.Context(), "未处理错误", "err", err)
	WriteErr(w, http.StatusInternalServerError, 500, "服务器内部错误")
}

func write(w http.ResponseWriter, httpStatus int, body Result) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(httpStatus)
	_ = json.NewEncoder(w).Encode(body)
}
