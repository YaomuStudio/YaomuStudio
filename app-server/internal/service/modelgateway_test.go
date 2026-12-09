package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modelgateway"
)

// flashserver 会把 ref 名改写（如 tts/omnivoice_flashrt、xym/hymt2_7b_fp8），
// 只靠 ref slug 无法对上目录 ID，需要用上游 weights_repo 兜底。
func TestMatchModelUsesWeightsRepo(t *testing.T) {
	models := []modelgateway.Model{
		{Ref: "tts/omnivoice_flashrt:1.0.3", WeightsRepo: "k2-fsa/OmniVoice", Preload: "preloaded"},
		{Ref: "xym/hymt2_7b_fp8:1.0.5", WeightsRepo: "Tencent-Hunyuan/Hy-MT2-7B", Preload: "preloaded"},
		{Ref: "xym/Qwen3-ASR-1.7B-with-Qwen3-ForcedAligner-0.6B:1.0.3", WeightsRepo: "Qwen/Qwen3-ASR-1.7B", Preload: "preloaded"},
	}

	cases := []struct {
		name  string
		slot  ModelSlot
		wantR string
	}{
		{
			name:  "voice-clone via weights_repo",
			slot:  ModelSlot{Slot: "voice-clone", ModelID: "k2-fsa/OmniVoice", ModelRef: "k2-fsa/OmniVoice"},
			wantR: "tts/omnivoice_flashrt:1.0.3",
		},
		{
			name:  "translate via weights_repo",
			slot:  ModelSlot{Slot: "translate", ModelID: "Tencent-Hunyuan/Hy-MT2-7B", ModelRef: "Tencent-Hunyuan/Hy-MT2-7B"},
			wantR: "xym/hymt2_7b_fp8:1.0.5",
		},
		{
			name: "asr via ref slug",
			slot: ModelSlot{
				Slot:     "asr",
				ModelID:  "Qwen/Qwen3-ASR-1.7B-with-Qwen3-ForcedAligner-0.6B",
				ModelRef: "Qwen/Qwen3-ASR-1.7B-with-Qwen3-ForcedAligner-0.6B",
			},
			wantR: "xym/Qwen3-ASR-1.7B-with-Qwen3-ForcedAligner-0.6B:1.0.3",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, ok := matchModel(tc.slot, models)
			if !ok {
				t.Fatalf("expected match for %s", tc.slot.Slot)
			}
			if m.Ref != tc.wantR {
				t.Fatalf("matched %q, want %q", m.Ref, tc.wantR)
			}
		})
	}
}

func TestMatchModelNoFalsePositive(t *testing.T) {
	models := []modelgateway.Model{
		{Ref: "tts/omnivoice_flashrt:1.0.3", WeightsRepo: "k2-fsa/OmniVoice"},
	}
	slot := ModelSlot{Slot: "translate", ModelID: "Tencent-Hunyuan/Hy-MT2-7B", ModelRef: "Tencent-Hunyuan/Hy-MT2-7B"}
	if _, ok := matchModel(slot, models); ok {
		t.Fatal("translate should not match omnivoice")
	}
}

func TestApplyModelGatewayPreloadEvidenceMarksReady(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"loaded": []any{},
			"models": []map[string]any{
				{"ref": "xym/PP-OCRv6:1.0.0", "weights_repo": "PaddlePaddle/PP-OCRv6_medium_det_safetensors", "preload": "preloaded"},
				{"ref": "aodianyun/MiniMax-Remover:1.0.5", "weights_repo": "zibojia/minimax-remover", "preload": "preloaded"},
				{"ref": "xym/Qwen3-ASR-1.7B-with-Qwen3-ForcedAligner-0.6B:1.0.3", "weights_repo": "Qwen/Qwen3-ASR-1.7B", "preload": "preloaded"},
				{"ref": "tts/omnivoice_flashrt:1.0.3", "weights_repo": "k2-fsa/OmniVoice", "preload": "absent"},
			},
		})
	}))
	defer srv.Close()

	svc := &Service{
		modelGateway: modelgateway.New(srv.URL, ""),
		modelSlots: []ModelSlot{
			{Slot: "ocr", ModelID: "baidu/PP-OCRv6", ModelRef: "baidu/PP-OCRv6"},
			{Slot: "subtitle-erase", ModelID: "zibojia/minimax-remover", ModelRef: "zibojia/minimax-remover"},
			{Slot: "asr", ModelID: "Qwen/Qwen3-ASR-1.7B-with-Qwen3-ForcedAligner-0.6B", ModelRef: "Qwen/Qwen3-ASR-1.7B-with-Qwen3-ForcedAligner-0.6B"},
			{Slot: "voice-clone", ModelID: "k2-fsa/OmniVoice", ModelRef: "k2-fsa/OmniVoice"},
		},
	}
	caps := []domain.Capability{
		{Slot: "ocr", State: domain.SlotStateNeedsSetup, ReasonCode: "CAPABILITY_UNVERIFIED", ActionIDs: []domain.ID{"open_model_setup"}},
		{Slot: "subtitle-erase", State: domain.SlotStateNeedsSetup, ReasonCode: "MODEL_NOT_INSTALLED", ActionIDs: []domain.ID{"open_model_setup"}},
		{Slot: "asr", State: domain.SlotStateNeedsSetup, ReasonCode: "MODEL_NOT_INSTALLED", ActionIDs: []domain.ID{"open_model_setup"}},
		{Slot: "voice-clone", State: domain.SlotStateNeedsSetup, ReasonCode: "MODEL_NOT_INSTALLED", ActionIDs: []domain.ID{"open_model_setup"}},
	}
	svc.applyModelGatewayPreloadEvidence(context.Background(), caps)

	want := map[domain.CapabilitySlotKey]domain.SlotState{
		"ocr":            domain.SlotStateReady,
		"subtitle-erase": domain.SlotStateReady,
		"asr":            domain.SlotStateReady,
		"voice-clone":    domain.SlotStateNeedsSetup, // 未 preloaded，不应置 READY
	}
	for _, c := range caps {
		if c.State != want[c.Slot] {
			t.Fatalf("%s state=%s want %s", c.Slot, c.State, want[c.Slot])
		}
		if c.State == domain.SlotStateReady && (c.ReasonCode != "" || len(c.ActionIDs) != 0) {
			t.Fatalf("%s READY must clear stale reason/actions, got reason=%q actions=%v", c.Slot, c.ReasonCode, c.ActionIDs)
		}
	}
}
