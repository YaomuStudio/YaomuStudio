package openai

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/execadapter"
)

const testOCRCoarse = `1
00:00:00,000 --> 00:00:01,000
穿越修仙世界

2
00:00:01,000 --> 00:00:03,000
八十年了

3
00:00:03,000 --> 00:00:04,000
我做的了AK

4
00:00:04,000 --> 00:00:05,000
搓的出坦克
`

const testASRCoarse = `1
00:00:00,000 --> 00:00:05,000
穿越修仙世界八十年了，我做得了 A K，做得出坦克。
`

func TestExtractRequiresPositions(t *testing.T) {
	if !extractRequiresPositions(map[string]any{"extract": map[string]any{"require_positions": true}}) {
		t.Fatal("require_positions=true not detected")
	}
	if extractRequiresPositions(map[string]any{"extract": map[string]any{"mode": "asr_ocr"}}) {
		t.Fatal("missing require_positions must default false")
	}
}

func TestASROCRReturnOCRFailure(t *testing.T) {
	timeout := execadapter.Result{Error: &execadapter.ExecError{
		Code: domain.ExecCodeGatewayTimeout, Message: "task.model_timeout", Retryable: true,
	}}
	noCues := execadapter.Result{Error: &execadapter.ExecError{
		Code: domain.ExecCodeOCRNoSubtitles, Message: "ocr produced no subtitle cues",
	}}
	ocrError := execadapter.Result{Error: &execadapter.ExecError{
		Code: string(domain.ErrorCodeInvalidRequest), Message: "ocr input is not a readable video",
	}}
	ok := execadapter.Result{}
	if !asrocrReturnOCRFailure(timeout, false) {
		t.Fatal("gateway timeout must fail 04 instead of falling back to ASR")
	}
	if !asrocrReturnOCRFailure(ocrError, true) {
		t.Fatal("real OCR error must fail 04 when positions are required")
	}
	if asrocrReturnOCRFailure(noCues, true) {
		t.Fatal("legitimate empty OCR result must not be treated as failure")
	}
	if asrocrReturnOCRFailure(noCues, false) {
		t.Fatal("no-cue OCR may fall back to ASR for extract-only runs")
	}
	if asrocrReturnOCRFailure(ok, true) {
		t.Fatal("successful OCR must not be treated as failure")
	}
}

func TestWriteEmptyOCRPositions(t *testing.T) {
	dir := t.TempDir()
	outputs, err := writeEmptyOCRPositions(dir, ocrVideoMeta{Duration: 12.5, FPS: 30, Width: 1920, Height: 1080})
	if err != nil {
		t.Fatalf("writeEmptyOCRPositions: %v", err)
	}
	if len(outputs) != 2 {
		t.Fatalf("outputs = %+v", outputs)
	}
	positions, err := os.ReadFile(filepath.Join(dir, ocrPositionsName))
	if err != nil {
		t.Fatalf("read positions: %v", err)
	}
	var parsedPositions []json.RawMessage
	if err := json.Unmarshal(positions, &parsedPositions); err != nil || len(parsedPositions) != 0 {
		t.Fatalf("positions = %s err=%v, want empty JSON array", positions, err)
	}
	summary, err := os.ReadFile(filepath.Join(dir, ocrSubtitlePositionsName))
	if err != nil {
		t.Fatalf("read summary: %v", err)
	}
	var parsedSummary subtitlePositions
	if err := json.Unmarshal(summary, &parsedSummary); err != nil {
		t.Fatalf("summary decode: %v", err)
	}
	if parsedSummary.DetectionsCount != 0 || parsedSummary.VideoWidth != 1920 ||
		parsedSummary.VideoHeight != 1080 || parsedSummary.FPS != 30 {
		t.Fatalf("summary = %+v", parsedSummary)
	}
	if got := mergeOCRWithASR("", testASRCoarse); got != testASRCoarse {
		t.Fatalf("empty OCR merge = %q, want ASR fallback", got)
	}
}

func TestMergeOCRWithASRKeepsOCRSegmentationForCoarseASR(t *testing.T) {
	merged := mergeOCRWithASR(testOCRCoarse, testASRCoarse)
	cues := parseSRTCues(merged)
	if len(cues) != 4 {
		t.Fatalf("cues = %d, want 4: %s", len(cues), merged)
	}
	want := []string{"穿越修仙世界", "八十年了", "我做的了AK", "搓的出坦克"}
	for i, cue := range cues {
		if cue.text != want[i] {
			t.Fatalf("cue %d = %q, want %q (merged=%s)", i, cue.text, want[i], merged)
		}
	}
}

func TestMergeOCRWithASRCorrectsAlignedCue(t *testing.T) {
	ocr := "1\n00:00:00,000 --> 00:00:01,000\n我做的了AK\n"
	asr := "1\n00:00:00,000 --> 00:00:01,000\n我做得了AK\n"
	merged := mergeOCRWithASR(ocr, asr)
	cues := parseSRTCues(merged)
	if len(cues) != 1 || cues[0].text != "我做得了AK" {
		t.Fatalf("merged = %s, cues = %+v", merged, cues)
	}
}
