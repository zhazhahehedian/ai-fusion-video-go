package generation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/media"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/sqlcdb"
)

type ImageExecutor struct {
	q       *sqlcdb.Queries
	store   *media.ManagedService
	network imageNetwork
}

func NewImageExecutor(db *sql.DB, store *media.ManagedService) *ImageExecutor {
	return &ImageExecutor{q: sqlcdb.New(db), store: store, network: productionImageNetwork()}
}

func (x *ImageExecutor) execute(ctx context.Context, repo *Repository, job Job) error {
	sub, err := x.q.GetGenerationSubmissionByID(ctx, job.SubmissionID)
	if err != nil {
		return err
	}
	permitted, err := executionPermitted(ctx, x.q, sub)
	if err != nil {
		return err
	}
	now, err := repo.Now(ctx)
	if err != nil {
		return err
	}
	claim := job.Claim()
	if job.CancelRequested || sub.CancelRequested || !permitted {
		return repo.FailImageJob(ctx, claim, StateCancelled, "EXECUTION_STOPPED", "图片作业已取消或执行身份已失效")
	}
	if stop, state, code, msg := gateExecution(true, false, job.Phase, now, job.DeadlineAt); stop {
		return repo.FailImageJob(ctx, claim, state, code, msg)
	}
	if err := repo.StartImageJob(ctx, claim); err != nil {
		return err
	}
	switch job.Phase {
	case PhaseNew, PhasePreparing:
		return x.submit(ctx, repo, sub, job)
	case PhaseSubmitting:
		attempt, err := repo.GetActiveAttempt(ctx, job.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if errors.Is(err, sql.ErrNoRows) || !attempt.AcknowledgedAt.Valid || len(attempt.ResultJson) == 0 {
			return x.unknown(ctx, repo, claim, "提交阶段恢复时缺少已确认的同步图片回执")
		}
		return x.applyAndReceive(ctx, repo, sub, job, attempt.ID, attempt.ResultJson)
	case PhaseIngesting:
		return x.receive(ctx, repo, sub, job)
	default:
		return repo.FailImageJob(ctx, claim, StateFailed, "UNSUPPORTED_PHASE", "同步图片作业的执行阶段无效")
	}
}

func (x *ImageExecutor) provider(ctx context.Context, sub sqlcdb.AfvGenerationSubmission) (sqlcdb.GetImageProviderRow, error) {
	api, err := x.q.GetImageProvider(ctx, sub.ApiConfigID)
	if errors.Is(err, sql.ErrNoRows) {
		return api, apperr.Conflict("受理时绑定的供应商已不可用")
	}
	if err != nil {
		return api, errors.New("读取图片供应商配置失败")
	}
	if api.ApiHash != sub.ApiConfigHash {
		return api, apperr.Conflict("供应商配置与受理时不一致")
	}
	return api, nil
}

func (x *ImageExecutor) prepare(ctx context.Context, sub sqlcdb.AfvGenerationSubmission, job Job) (imageProvider, []byte, error) {
	var p imageProvider
	var model imageSnapshot
	if err := json.Unmarshal(sub.ModelSnapshotJson, &model); err != nil {
		return p, nil, errors.New("图片模型快照无效")
	}
	var input struct {
		ID      int64  `json:"id"`
		ModelID int64  `json:"modelId"`
		Prompt  string `json:"prompt"`
		Refs    string `json:"refImageUrls"`
	}
	if err := json.Unmarshal(job.InputJSON, &input); err != nil {
		return p, nil, errors.New("图片作业输入无效")
	}
	if input.ID != sub.TaskID || input.ModelID != job.ModelID || strings.TrimSpace(input.Prompt) == "" ||
		(input.Refs != "" && input.Refs != "[]") || model.ID != job.ModelID || model.ModelType != 2 ||
		model.APIConfigID != sub.ApiConfigID || model.Protocol != "openai" || strings.TrimSpace(model.Code) == "" {
		return p, nil, errors.New("图片作业输入与受理快照不匹配")
	}
	ids, err := resultItemIDs(job.InputJSON, job.ItemID)
	if err != nil {
		return p, nil, errors.New("图片结果条目绑定无效")
	}
	current, err := x.q.GetImageSubmissionModel(ctx, job.ModelID)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil, errors.New("图片模型已停用或删除")
	}
	if err != nil {
		return p, nil, errors.New("读取图片模型失败")
	}
	if !job.PermitHeld || current.MaxConcurrency.Int32 < 1 || !current.ApiConfigID.Valid || current.ApiConfigID.Int64 != sub.ApiConfigID {
		return p, nil, errors.New("图片模型额度或供应商绑定已失效")
	}
	api, err := x.provider(ctx, sub)
	if err != nil {
		return p, nil, err
	}
	if imageProtocol(current.ModelProtocol.String, api.ImageProtocol.String) != "openai" || current.ComfyuiWorkflowID.Valid || strings.TrimSpace(current.CapabilityPresetCode.String) != "" {
		return p, nil, errors.New("图片模型协议已变更")
	}
	if err := checkImageStorage(ctx, x.q); err != nil {
		return p, nil, errors.New("默认图片存储不可用")
	}
	p, err = configuredProvider(api)
	if err != nil {
		return p, nil, err
	}
	body, err := imageRequestBody(model, input.Prompt, len(ids))
	return p, body, err
}

func (x *ImageExecutor) submit(ctx context.Context, repo *Repository, sub sqlcdb.AfvGenerationSubmission, job Job) error {
	claim := job.Claim()
	attemptID := job.ActiveAttemptID
	if attemptID == nil {
		id := newUUID()
		// 摘要绑定冻结的作业输入，避免将提示词或配置凭据复制进 attempt。
		summary, err := json.Marshal(map[string]string{"inputSha256": fmt.Sprintf("%x", sha256.Sum256(job.InputJSON)), "protocol": "openai"})
		if err != nil {
			return err
		}
		if err := repo.PrepareAttempt(ctx, claim, id, summary); err != nil {
			return err
		}
		attemptID = &id
	}
	p, body, err := x.prepare(ctx, sub, job)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return repo.FailImageJob(ctx, claim, StateFailed, "IMAGE_PREPARATION_FAILED", err.Error())
	}
	if err := repo.MarkAttemptSubmitting(ctx, claim, *attemptID); err != nil {
		return err
	}
	receipt, postErr := p.submit(ctx, body, x.network.postTimeout)
	if postErr != nil && len(receipt.Outputs) == 0 {
		return x.unknown(ctx, repo, claim, postErr.Error())
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	// 已收到的回执独立于请求取消和 owner epoch；仅应用回执需要当前租约。
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := repo.RecordAttemptReceipt(save, *attemptID, nil, raw); err != nil {
		return err
	}
	// 完整解析后关闭响应失败也要先登记回执；清理错误仍交给 worker 记录。
	return errors.Join(postErr, x.applyAndReceive(ctx, repo, sub, job, *attemptID, raw))
}

func (x *ImageExecutor) unknown(ctx context.Context, repo *Repository, claim Claim, cause string) error {
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return repo.FailImageJob(finish, claim, StateUnknownSubmission, "UNKNOWN_SUBMISSION", cause+"，请求已越过付费边界，禁止重新提交")
}

func (x *ImageExecutor) applyAndReceive(ctx context.Context, repo *Repository, sub sqlcdb.AfvGenerationSubmission, job Job, attemptID string, receipt json.RawMessage) error {
	if err := repo.ApplyAttemptReceiptToIngesting(ctx, job.Claim(), attemptID); err != nil {
		return err
	}
	job.Phase, job.ResultJSON = PhaseIngesting, receipt
	return x.receive(ctx, repo, sub, job)
}

func (x *ImageExecutor) receive(ctx context.Context, repo *Repository, sub sqlcdb.AfvGenerationSubmission, job Job) error {
	claim := job.Claim()
	ids, err := resultItemIDs(job.InputJSON, job.ItemID)
	if err != nil {
		return err
	}
	var receipt imageReceipt
	if err := json.Unmarshal(job.ResultJSON, &receipt); err != nil || len(receipt.Outputs) == 0 {
		return repo.FailImageJob(ctx, claim, StateFailed, "INVALID_IMAGE_RECEIPT", "图片结果检查点无效")
	}
	if len(receipt.Outputs) > len(ids) {
		// 生命周期先按真实结果数结案，保留整份回执，跳过下载和入库。
		return repo.PublishImageJobResults(ctx, claim, make([]ImageItemOutput, len(receipt.Outputs)))
	}
	var provider *imageProvider
	outputs := make([]ImageItemOutput, 0, len(receipt.Outputs))
	for i, source := range receipt.Outputs {
		var data []byte
		switch {
		case source.URL != "" && source.Base64 == "":
			if provider == nil {
				api, err := x.provider(ctx, sub)
				if err != nil {
					return x.receiveError(ctx, repo, job, err)
				}
				p, err := configuredProvider(api)
				if err != nil {
					return x.receiveError(ctx, repo, job, apperr.BadRequest("下载所需供应商配置无效"))
				}
				provider = &p
			}
			data, err = x.network.download(ctx, *provider, source.URL)
		case source.Base64 != "" && source.URL == "":
			data, err = decodeImageData(source.Base64)
		default:
			err = apperr.BadRequest("检查点中的图片来源无效")
		}
		if err != nil {
			return x.receiveError(ctx, repo, job, err)
		}
		ref, err := x.store.IngestImage(ctx, media.ImageIntake{
			UserID: sub.ActorUserID, ProjectID: job.ProjectID,
			RequestID: fmt.Sprintf("generation:image:%d:item-%d-image", sub.TaskID, ids[i]),
		}, data)
		if err != nil {
			return x.receiveError(ctx, repo, job, err)
		}
		outputs = append(outputs, ImageItemOutput{ImageURL: ref})
	}
	return repo.PublishImageJobResults(ctx, claim, outputs)
}

func (x *ImageExecutor) receiveError(ctx context.Context, repo *Repository, job Job, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var app *apperr.Error
	if errors.As(err, &app) && app.HTTPStatus < 500 && app.ErrorCode != "MEDIA_INGEST_IN_PROGRESS" {
		return repo.FailImageJob(ctx, job.Claim(), StateFailed, "IMAGE_RESULT_INVALID", app.Msg)
	}
	code, msg := "IMAGE_INGEST_RETRY", "图片结果接收暂时失败"
	if job.Errors >= 8 {
		return repo.FailImageJob(ctx, job.Claim(), StateFailed, "IMAGE_INGEST_RETRIES_EXHAUSTED", "图片结果接收重试次数已用尽")
	}
	return repo.WaitForNextPoll(ctx, job.Claim(), min(60, 2<<uint(job.Errors)), PhaseIngesting, &code, &msg)
}
