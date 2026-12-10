package generation

import (
	"encoding/json"
	"testing"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/sqlcdb"
)

func TestImageProtocol(t *testing.T) {
	for _, tc := range []struct{ model, provider, want string }{
		{" OpenAI ", "other", "openai"},
		{"  ", " OpEnAi ", "openai"},
		{"other", "openai", "other"},
	} {
		if got := imageProtocol(tc.model, tc.provider); got != tc.want {
			t.Errorf("protocol(%q,%q) = %q, want %q", tc.model, tc.provider, got, tc.want)
		}
	}
}

func TestImageBatchConfiguration(t *testing.T) {
	for _, tc := range []struct {
		config string
		single bool
		bad    bool
	}{
		{`{}`, false, false},
		{`{"singleImagePerRequest":null,"disableBatchCount":true}`, true, false},
		{`{"singleImagePerRequest":false,"disableBatchCount":true}`, false, false},
		{`{"singleImagePerRequest":" TRUE "}`, true, false},
		{`{"disableBatchCount":"false"}`, false, false},
		{`{"singleImagePerRequest":1}`, true, false},
		{`{"disableBatchCount":0}`, false, false},
		{`{"disableBatchCount":"yes"}`, true, false},
		{`{"singleImagePerRequest":2}`, false, true},
	} {
		t.Run(tc.config, func(t *testing.T) {
			var config map[string]json.RawMessage
			if err := json.Unmarshal([]byte(tc.config), &config); err != nil {
				t.Fatal(err)
			}
			got, err := singleImagePerRequest(config)
			if got != tc.single || (err != nil) != tc.bad {
				t.Fatalf("single=%t err=%v", got, err)
			}
		})
	}
}

func TestImageContentHash(t *testing.T) {
	req := ImageRequest{RequestID: "Snow", Scope: &ImageScope{UserID: 17}, Prompt: "山", Count: 2}
	hash, err := req.contentHash()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		change func(*ImageRequest)
		same   bool
	}{
		{func(r *ImageRequest) { r.RequestID = "other" }, true},
		{func(r *ImageRequest) { r.Scope = nil }, true},
		{func(r *ImageRequest) { r.Count++ }, false},
		{func(r *ImageRequest) { r.RefImageURLs = "[]" }, false},
	} {
		copy := req
		tc.change(&copy)
		got, err := copy.contentHash()
		if err != nil || (got == hash) != tc.same {
			t.Fatalf("hash equality=%t, want %t, err=%v", got == hash, tc.same, err)
		}
	}

	// 旧版对 requestId=Snow、userId=17、prompt=山、count=2 的完整 DTO 求摘要。
	const old = "36b23ce526c0c4b4b2be685450258f6eb6739633037f874e48aec30c67bf10fc"
	stored := sqlcdb.AfvGenerationSubmission{RequestID: req.RequestID, ContextJson: json.RawMessage(`{"origin":"http"}`)}
	req.RequestID = "snow"
	got, err := replayImageHash(stored, req, hash)
	if err != nil || got != old {
		t.Fatalf("旧受理记录大小写重放失败: %v", err)
	}
}
