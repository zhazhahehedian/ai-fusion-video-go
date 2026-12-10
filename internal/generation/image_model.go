package generation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/sqlcdb"
)

type imageModel struct {
	snapshot json.RawMessage
	apiID    int64
	apiHash  string
	single   bool
}

func loadImageModel(ctx context.Context, q *sqlcdb.Queries, id int64) (imageModel, error) {
	row, err := q.GetImageSubmissionModel(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return imageModel{}, apperr.BadRequest("图片模型不存在、已停用或类型不匹配")
	}
	if err != nil {
		return imageModel{}, err
	}
	if !row.ApiConfigID.Valid {
		return imageModel{}, apperr.BadRequest("图片模型未绑定供应商配置")
	}
	api, err := q.GetImageSubmissionAPI(ctx, row.ApiConfigID.Int64)
	if errors.Is(err, sql.ErrNoRows) {
		return imageModel{}, apperr.Coded(409, "GENERATION_PROVIDER_UNAVAILABLE", "供应商配置不存在或已停用")
	}
	if err != nil {
		return imageModel{}, err
	}
	protocol := imageProtocol(row.ModelProtocol.String, api.ImageProtocol.String)
	if protocol != "openai" || row.ComfyuiWorkflowID.Valid || row.CapabilityPresetCode.String != "" {
		return imageModel{}, apperr.BadRequest("当前仅支持自定义能力配置的 OpenAI 图片模型")
	}
	if strings.TrimSpace(row.Code) == "" || row.MaxConcurrency.Int32 < 1 {
		return imageModel{}, apperr.BadRequest("模型缺少代码或正数并发上限")
	}
	config := map[string]json.RawMessage{}
	if strings.TrimSpace(row.Config.String) != "" {
		if err := json.Unmarshal([]byte(row.Config.String), &config); err != nil || config == nil {
			return imageModel{}, apperr.BadRequest("图片模型能力配置须为 JSON 对象")
		}
	}
	single, err := singleImagePerRequest(config)
	if err != nil {
		return imageModel{}, err
	}
	snapshot, err := json.Marshal(map[string]any{
		"id": id, "code": row.Code, "modelType": 2, "modelProtocol": protocol,
		"config": config, "apiConfigId": row.ApiConfigID.Int64, "maxConcurrency": row.MaxConcurrency.Int32,
	})
	if err != nil {
		return imageModel{}, err
	}
	return imageModel{snapshot: snapshot, apiID: row.ApiConfigID.Int64, apiHash: api.ApiHash, single: single}, nil
}

func imageProtocol(model, provider string) string {
	protocol := strings.TrimSpace(model)
	if protocol == "" {
		protocol = strings.TrimSpace(provider)
	}
	return strings.ToLower(protocol)
}

func singleImagePerRequest(config map[string]json.RawMessage) (bool, error) {
	for _, key := range []string{"singleImagePerRequest", "disableBatchCount"} {
		raw, ok := config[key]
		if !ok || string(raw) == "null" {
			continue
		}
		value := string(raw)
		if raw[0] == '"' {
			if err := json.Unmarshal(raw, &value); err != nil {
				return false, err
			}
		}
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "true", "1", "yes":
			return true, nil
		case "false", "0", "no":
			return false, nil
		default:
			return false, apperr.BadRequest("模型的单图请求配置须为布尔值")
		}
	}
	return false, nil
}

// 与 Java 内置本地存储规则一致：配置表为空时使用内置本地存储。
func checkImageStorage(ctx context.Context, q *sqlcdb.Queries) error {
	rows, err := q.ListImageStorageChoices(ctx)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	active := 0
	for _, row := range rows {
		if row.IsDefault != 1 || row.Status != 1 {
			continue
		}
		active++
		if strings.TrimSpace(row.Type) != "local" || strings.TrimSpace(row.BasePath.String) == "" {
			return apperr.Coded(400, "MEDIA_STORAGE_CONFIGURATION_INVALID", "当前图片受理需要已配置根目录的本地默认存储")
		}
	}
	if active != 1 {
		return apperr.Coded(400, "MEDIA_STORAGE_CONFIGURATION_INVALID", "请设置且只设置一个启用的默认存储配置")
	}
	return nil
}
