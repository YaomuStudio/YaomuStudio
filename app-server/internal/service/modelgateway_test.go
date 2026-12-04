package service

import (
	"testing"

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
