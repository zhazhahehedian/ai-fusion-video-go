package httpapi

import (
	"mime"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/auth"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/logging"
)

func (d Deps) handleManagedAccess(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.SessionFrom(r.Context())
	if !ok {
		WriteError(w, r, apperr.Unauthorized("未登录"))
		return
	}
	if session.CurrentTeamID != nil {
		WriteError(w, r, apperr.Forbidden("当前只支持个人范围的托管图片"))
		return
	}
	var download bool
	if v := r.URL.Query().Get("download"); v != "" {
		var err error
		download, err = strconv.ParseBool(v)
		if err != nil {
			WriteError(w, r, apperr.BadRequest("download 必须为布尔值"))
			return
		}
	}
	result, err := d.ManagedMedia.IssueAccess(r.Context(), chi.URLParam(r, "id"), session.UserID, download)
	if err != nil {
		WriteError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	WriteOK(w, result)
}

func (d Deps) handleManagedContent(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	content, err := d.ManagedMedia.ReadContent(r.Context(), chi.URLParam(r, "id"), r.URL.Query().Get("ticket"))
	if err != nil {
		WriteError(w, r, err)
		return
	}
	disposition := "inline"
	if content.Download {
		disposition = "attachment"
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": content.Name}))
	w.Header().Set("Content-Type", content.MIME)
	w.Header().Set("Content-Length", strconv.Itoa(len(content.Bytes)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	if _, err := w.Write(content.Bytes); err != nil {
		logging.From(r.Context()).WarnContext(r.Context(), "发送托管图片失败", "err", err)
	}
}
