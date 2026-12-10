package scheduler

import (
	"context"
	"testing"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
)

// 整轨克隆（走 Runner）必须把模型页选中的克隆模型投影为 clone_model，
// 否则 voice-clone.py 会忽略覆盖值、按写死的常量请求模型。
func TestProjectFileInputParamProjectsCloneModel(t *testing.T) {
	out := projectFileInputParam(
		context.Background(), nil, domain.Task{}, voiceCloneAdapterID,
		map[string]any{}, "", "k2-fsa/OmniVoice",
	)
	if out["clone_model"] != "k2-fsa/OmniVoice" {
		t.Fatalf("clone_model = %v, want k2-fsa/OmniVoice", out["clone_model"])
	}
}

// 未选择覆盖值时不应写入 clone_model，让 Runner 回退规则默认。
func TestProjectFileInputParamOmitsEmptyCloneModel(t *testing.T) {
	out := projectFileInputParam(
		context.Background(), nil, domain.Task{}, voiceCloneAdapterID,
		map[string]any{}, "", "",
	)
	if _, ok := out["clone_model"]; ok {
		t.Fatalf("clone_model should be absent when empty, got %v", out["clone_model"])
	}
}
