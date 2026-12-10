package generation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/auth"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/sqlcdb"
)

const KindImage = "IMAGE"

var imageRequestID = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,128}$`)
var emptyImageRefs = regexp.MustCompile(`^\[[ \t\r\n]*\]$`)

type ImageScope struct {
	UserID int64  `json:"userId"`
	TeamID *int64 `json:"teamId"`
}

type ImageRequest struct {
	RequestID         string      `json:"requestId,omitempty"`
	Scope             *ImageScope `json:"scope,omitempty"`
	ProjectID         *int64      `json:"projectId"`
	ModelID           int64       `json:"modelId"`
	Prompt            string      `json:"prompt"`
	Count             int32       `json:"count"`
	Category          *string     `json:"category"`
	PromptTemplateID  *int64      `json:"promptTemplateId"`
	WorkflowVersionID *int64      `json:"workflowVersionId"`
	RefImageURLs      string      `json:"refImageUrls"`
	Ratio             string      `json:"ratio"`
	AspectRatio       string      `json:"aspectRatio"`
	Resolution        string      `json:"resolution"`
	Width             *int32      `json:"width"`
	Height            *int32      `json:"height"`
}

func (r ImageRequest) validateIdentity(actor auth.Session) error {
	if r.Scope == nil || r.Scope.UserID == 0 {
		return apperr.BadRequest("请先确认当前生成账号与团队")
	}
	if r.Scope.UserID != actor.UserID || r.Scope.TeamID != nil || actor.CurrentTeamID != nil {
		return apperr.Coded(409, "GENERATION_SCOPE_CHANGED", "当前仅支持已确认的个人账号范围")
	}
	if !imageRequestID.MatchString(r.RequestID) {
		return apperr.BadRequest("生成请求标识无效")
	}
	if r.ProjectID != nil && *r.ProjectID <= 0 {
		return apperr.BadRequest("项目编号无效")
	}
	return nil
}

func (r ImageRequest) validateContent() error {
	if strings.TrimSpace(r.Prompt) == "" || len(r.Prompt) > 65535 {
		return apperr.BadRequest("提示词不能为空且须在 65535 字节以内")
	}
	if r.Count < 1 || r.Count > 32 {
		return apperr.BadRequest("一次生成数量必须为 1 至 32")
	}
	if r.ModelID <= 0 {
		return apperr.BadRequest("模型编号无效")
	}
	if r.Category != nil && utf8.RuneCountInString(*r.Category) > 64 {
		return apperr.BadRequest("任务分类最多 64 个字符")
	}
	if r.WorkflowVersionID != nil || r.PromptTemplateID != nil {
		return apperr.BadRequest("当前图片受理仅支持直接填写提示词的普通模型")
	}
	if r.RefImageURLs != "" && r.RefImageURLs != "[]" {
		return apperr.BadRequest("当前图片受理仅支持纯文生图")
	}
	if r.Width != nil || r.Height != nil || r.Resolution != "" || r.Ratio != "" || r.AspectRatio != "" {
		return apperr.BadRequest("当前图片受理仅支持模型默认尺寸")
	}
	return nil
}

func (r ImageRequest) contentHash() (string, error) {
	// 作用域与幂等键用于定位记录，摘要仅覆盖业务输入。
	r.RequestID = ""
	r.Scope = nil
	return hashImageJSON(r)
}

func hashImageJSON(r ImageRequest) (string, error) {
	body, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:]), nil
}

// 仅旧版 Go HTTP 图片记录没有摘要版本，且曾对包括原始 requestId 的 DTO 求摘要。
// 按记录格式选择唯一校验算法，重放既不重写受理记录，也不在摘要不匹配时切换算法。
func replayImageHash(stored sqlcdb.AfvGenerationSubmission, original ImageRequest, contentHash string) (string, error) {
	var identity struct {
		Origin           string `json:"origin"`
		ImageHashVersion *int   `json:"imageHashVersion"`
	}
	if err := json.Unmarshal(stored.ContextJson, &identity); err != nil {
		return "", fmt.Errorf("读取图片受理摘要版本: %w", err)
	}
	if identity.Origin == "http" && identity.ImageHashVersion == nil {
		original.RequestID = stored.RequestID
		return hashImageJSON(original)
	}
	if identity.ImageHashVersion != nil && *identity.ImageHashVersion == 2 {
		return contentHash, nil
	}
	return "", fmt.Errorf("图片受理 %s 使用未知的摘要格式", stored.ID)
}

func imageRequestConflict() error {
	return apperr.Coded(409, "GENERATION_IDEMPOTENCY_CONFLICT", "同一请求 ID 不能提交不同的生成命令")
}

func (s *Service) SubmitImage(ctx context.Context, actor auth.Session, req ImageRequest) (string, error) {
	if err := req.validateIdentity(actor); err != nil {
		return "", err
	}
	original := req
	req.RefImageURLs = strings.TrimSpace(req.RefImageURLs)
	if emptyImageRefs.MatchString(req.RefImageURLs) {
		req.RefImageURLs = "[]"
	}
	hash, err := req.contentHash()
	if err != nil {
		return "", err
	}
	scope := ScopeKey(actor.UserID)
	var publicID string
	err = withTx(ctx, s.db, func(tx *sql.Tx) error {
		q := sqlcdb.New(tx)
		if _, err := q.LockImageSubmitter(ctx, actor.UserID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return apperr.Forbidden("当前用户不可用")
			}
			return err
		}
		var project sql.NullInt64
		if req.ProjectID != nil {
			project = sql.NullInt64{Int64: *req.ProjectID, Valid: true}
			if _, err := q.LockOwnedProjectByID(ctx, sqlcdb.LockOwnedProjectByIDParams{ID: project.Int64, OwnerID: actor.UserID}); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return apperr.Forbidden("无权访问该项目")
				}
				return err
			}
		}
		key := sqlcdb.LockGenerationSubmissionByScopeRequestParams{ScopeKey: scope, RequestID: req.RequestID}
		existing, err := q.GetGenerationSubmissionByScopeRequest(ctx, sqlcdb.GetGenerationSubmissionByScopeRequestParams(key))
		if err == nil {
			if existing.Kind != KindImage {
				return imageRequestConflict()
			}
			task, err := q.LockImageTaskByID(ctx, existing.TaskID)
			if errors.Is(err, sql.ErrNoRows) {
				return apperr.NotFound("生图任务不存在")
			}
			if err != nil {
				return err
			}
			locked, err := q.LockGenerationSubmissionByScopeRequest(ctx, key)
			if err != nil {
				return err
			}
			expected, err := replayImageHash(locked, original, hash)
			if err != nil {
				return err
			}
			if locked.RequestHash != expected || locked.Kind != KindImage || locked.TaskID != task.ID {
				return imageRequestConflict()
			}
			if task.ProjectID != project || (!project.Valid && task.UserID != actor.UserID) {
				return apperr.Forbidden("无权访问该任务")
			}
			publicID = locked.PublicTaskID
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		if err := req.validateContent(); err != nil {
			return err
		}
		model, err := loadImageModel(ctx, q, req.ModelID)
		if err != nil {
			return err
		}
		if err := checkImageStorage(ctx, q); err != nil {
			return err
		}
		publicID = newUUID()
		task := sqlcdb.CreateImageTaskParams{
			TaskID:    publicID,
			UserID:    actor.UserID,
			ProjectID: project,
			OwnerID:   sql.NullInt64{Int64: actor.UserID, Valid: true},
			Prompt:    sql.NullString{String: req.Prompt, Valid: true},
			ModelID:   sql.NullInt64{Int64: req.ModelID, Valid: true},
			Count:     sql.NullInt32{Int32: req.Count, Valid: true},
			Status:    sql.NullInt32{Valid: true},
		}
		if req.Category != nil {
			task.Category = sql.NullString{String: *req.Category, Valid: true}
		}
		if req.RefImageURLs != "" {
			task.RefImageUrls = json.RawMessage(req.RefImageURLs)
		}
		id, err := q.CreateImageTask(ctx, task)
		if err != nil {
			return err
		}
		submission := newUUID()
		identity, err := json.Marshal(map[string]any{"origin": "http", "actorUserId": actor.UserID, "imageHashVersion": 2})
		if err != nil {
			return err
		}
		if err := q.InsertGenerationSubmission(ctx, sqlcdb.InsertGenerationSubmissionParams{
			ID:                submission,
			RequestID:         req.RequestID,
			ScopeKey:          scope,
			RequestHash:       hash,
			Kind:              KindImage,
			TaskID:            id,
			PublicTaskID:      publicID,
			ActorUserID:       actor.UserID,
			ProjectID:         project,
			ContextJson:       identity,
			ModelSnapshotJson: model.snapshot,
			ApiConfigID:       model.apiID,
			ApiConfigHash:     model.apiHash,
			State:             StateQueued,
		}); err != nil {
			return err
		}
		// Echo 与图片共用受理唯一键，Echo 入队不持有用户行锁。
		stored, err := q.LockGenerationSubmissionByScopeRequest(ctx, key)
		if err != nil {
			return err
		}
		if stored.ID != submission {
			return imageRequestConflict()
		}
		items := make([]int64, req.Count)
		for i := range items {
			item, err := q.InsertQueuedImageItem(ctx, id)
			if err != nil {
				return err
			}
			items[i] = item
		}
		batch := len(items)
		if model.single {
			batch = 1
		}
		for start := 0; start < len(items); start += batch {
			group := items[start : start+batch]
			fields := map[string]any{
				"id": id, "taskId": publicID, "userId": actor.UserID,
				"projectId": req.ProjectID, "category": req.Category,
				"modelId": req.ModelID, "prompt": req.Prompt,
				"count": len(group), "_resultItemIds": group,
			}
			if req.RefImageURLs != "" {
				fields["refImageUrls"] = req.RefImageURLs
			}
			input, err := json.Marshal(fields)
			if err != nil {
				return err
			}
			if err := q.InsertRemoteGenerationJob(ctx, sqlcdb.InsertRemoteGenerationJobParams{
				ID:           newUUID(),
				SubmissionID: submission,
				ItemID:       group[0],
				ItemIndex:    int32(start),
				ModelID:      req.ModelID,
				ActorUserID:  actor.UserID,
				ProjectID:    project,
				InputJson:    input,
			}); err != nil {
				return err
			}
		}
		return enqueueAccepted(ctx, q, submission)
	})
	if err != nil {
		return "", err
	}
	return publicID, nil
}
