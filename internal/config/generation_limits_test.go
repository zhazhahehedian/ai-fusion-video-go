package config

import (
	"strings"
	"testing"
)

func TestGenerationClaimLimits(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("GENERATION_MAX_USER_JOBS", "2")
	t.Setenv("GENERATION_MAX_PROJECT_JOBS", "17")
	cfg, err := Load()
	if err != nil || cfg.GenerationMaxUserJobs != 2 || cfg.GenerationMaxProjectJobs != 17 {
		t.Fatalf("领取额度未按配置加载: %v", err)
	}
	for _, tc := range []struct{ key, value string }{
		{"GENERATION_MAX_USER_JOBS", "0"},
		{"GENERATION_MAX_PROJECT_JOBS", "-1"},
		{"GENERATION_MAX_USER_JOBS", "8.5"},
	} {
		t.Run(tc.key+tc.value, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatal("无效额度应在启动阶段报告配置项")
			}
		})
	}
}
