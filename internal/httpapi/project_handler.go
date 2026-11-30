package httpapi

import (
	"net/http"
	"strconv"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/auth"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/resource"
)

type createProjectReq struct {
	RequestID string         `json:"requestId"`
	Fields    map[string]any `json:"fields"`
}

func (d Deps) handleProjectPage(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.SessionFrom(r.Context())
	if !ok {
		WriteError(w, r, apperr.Unauthorized("未登录或登录已过期"))
		return
	}
	pageNo, err := queryInt(r, "pageNo", 1)
	if err != nil {
		WriteError(w, r, err)
		return
	}
	pageSize, err := queryInt(r, "pageSize", 10)
	if err != nil {
		WriteError(w, r, err)
		return
	}
	result, err := d.Projects.Page(r.Context(), session.UserID, pageNo, pageSize)
	if err != nil {
		WriteError(w, r, err)
		return
	}
	WriteOK(w, result)
}

func (d Deps) handleProjectList(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.SessionFrom(r.Context())
	if !ok {
		WriteError(w, r, apperr.Unauthorized("未登录或登录已过期"))
		return
	}
	list, err := d.Projects.List(r.Context(), session.UserID)
	if err != nil {
		WriteError(w, r, err)
		return
	}
	WriteOK(w, list)
}

func (d Deps) handleProjectCreate(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.SessionFrom(r.Context())
	if !ok {
		WriteError(w, r, apperr.Unauthorized("未登录或登录已过期"))
		return
	}
	var req createProjectReq
	if err := decodeJSON(r, &req); err != nil {
		WriteError(w, r, err)
		return
	}
	receipt, err := d.Commands.Execute(r.Context(), resource.CreateCommand{
		ReqID:   req.RequestID,
		ResType: resource.TypeProject,
		Fields:  req.Fields,
	}, resource.Context{ActorUserID: session.UserID})
	if err != nil {
		WriteError(w, r, err)
		return
	}
	WriteOK(w, receipt.Result)
}

func queryInt(r *http.Request, key string, defaultVal int) (int, error) {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return defaultVal, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, apperr.BadRequest(key + " 必须为整数")
	}
	return n, nil
}
