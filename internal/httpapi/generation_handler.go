package httpapi

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/auth"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/generation"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/resource"
)

type echoEnqueueReq struct {
	RequestID string `json:"requestId"`
	Prompt    string `json:"prompt"`
}

func handleGenerationScope(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.SessionFrom(r.Context())
	if !ok {
		WriteError(w, r, apperr.Unauthorized("未登录或登录已过期"))
		return
	}
	WriteOK(w, generation.ImageScope{UserID: session.UserID, TeamID: session.CurrentTeamID})
}

func registerGenerationExecutionReads(r chi.Router, read func(context.Context, int64, string) (*resource.ImageExecutionSummary, error)) {
	r.Get("/api/generation/executions/scope", handleGenerationScope)
	r.Get("/api/generation/image/{taskId}/execution", func(w http.ResponseWriter, r *http.Request) {
		session, ok := auth.SessionFrom(r.Context())
		if !ok {
			WriteError(w, r, apperr.Unauthorized("未登录或登录已过期"))
			return
		}
		summary, err := read(r.Context(), session.UserID, chi.URLParam(r, "taskId"))
		if err != nil {
			WriteError(w, r, err)
			return
		}
		WriteOK(w, summary)
	})
}

func (d Deps) handleImageSubmit(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.SessionFrom(r.Context())
	if !ok {
		WriteError(w, r, apperr.Unauthorized("未登录或登录已过期"))
		return
	}
	var req generation.ImageRequest
	if err := decodeJSON(r, &req); err != nil {
		WriteError(w, r, err)
		return
	}
	id, err := d.Generation.SubmitImage(r.Context(), session, req)
	if err != nil {
		WriteError(w, r, err)
		return
	}
	WriteOK(w, id)
}

func (d Deps) handleGenerationEcho(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.SessionFrom(r.Context())
	if !ok {
		WriteError(w, r, apperr.Unauthorized("未登录或登录已过期"))
		return
	}
	var req echoEnqueueReq
	if err := decodeJSON(r, &req); err != nil {
		WriteError(w, r, err)
		return
	}
	result, err := d.Generation.EnqueueEcho(r.Context(), session.UserID, generation.EchoRequest{
		RequestID: req.RequestID,
		Prompt:    req.Prompt,
	})
	if err != nil {
		WriteError(w, r, err)
		return
	}
	WriteOK(w, result)
}

func (d Deps) handleGenerationSubmissionGet(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.SessionFrom(r.Context())
	if !ok {
		WriteError(w, r, apperr.Unauthorized("未登录或登录已过期"))
		return
	}
	id := chi.URLParam(r, "id")
	if id == "" {
		WriteError(w, r, apperr.BadRequest("id 无效"))
		return
	}
	view, err := d.Generation.GetSubmission(r.Context(), session.UserID, id)
	if err != nil {
		WriteError(w, r, err)
		return
	}
	WriteOK(w, view)
}
