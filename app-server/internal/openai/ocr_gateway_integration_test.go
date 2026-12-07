package openai

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/execadapter"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

// TestOCRGatewayIntegration 是需要真实 flashserver + ffmpeg 的可选集成测试：
//
//	YAOMU_OCR_E2E=1
//	YAOMU_FLASHSERVER_URL=http://127.0.0.1:8790
//	YAOMU_OCR_E2E_VIDEO=/path/to/video.mp4
//	FFMPEG_BIN / FFPROBE_BIN 指向固定版本工具
//
// 默认跳过，保证 CI 不依赖外部 GPU 服务。
func TestOCRGatewayIntegration(t *testing.T) {
	if os.Getenv("YAOMU_OCR_E2E") != "1" {
		t.Skip("set YAOMU_OCR_E2E=1 to run against a real flashserver")
	}
	video := strings.TrimSpace(os.Getenv("YAOMU_OCR_E2E_VIDEO"))
	if video == "" {
		t.Skip("YAOMU_OCR_E2E_VIDEO is required")
	}
	baseURL := strings.TrimSpace(os.Getenv("YAOMU_FLASHSERVER_URL"))
	rules, err := modeladapter.Load(filepath.Join("..", "..", "config", "model-adapter-rules.json"))
	if err != nil {
		t.Fatalf("load rules: %v", err)
	}
	executor := NewExecutor(New(baseURL, ""), modeladapter.NewRegistry(rules))
	outDir := t.TempDir()
	req := execadapter.Request{
		Workspace: "ws", ServerEpoch: 1, TaskID: "task-ocr", StepID: "s1", Attempt: 1,
		Adapter: execadapter.ComponentRef{ID: ocrAdapterID},
		Params: map[string]any{
			"input":   video,
			"extract": map[string]any{"mode": "ocr", "ocr_quality": "fine", "ocr_language": "chinese"},
		},
		OutputDir: outDir,
	}
	result := executor.Execute(context.Background(), req, nil, nil)
	if result.Error != nil || result.TransportErr != nil {
		t.Fatalf("ocr execute = %+v / %v", result.Error, result.TransportErr)
	}
	raw, err := os.ReadFile(filepath.Join(outDir, ocrOutputName))
	if err != nil {
		t.Fatalf("read source.srt: %v", err)
	}
	if !strings.Contains(string(raw), "-->") {
		t.Fatalf("source.srt has no cues: %q", string(raw))
	}
	head := string(raw)
	if len(head) > 600 {
		head = head[:600]
	}
	t.Logf("source.srt head:\n%s", head)
	positions, err := os.ReadFile(filepath.Join(outDir, ocrPositionsName))
	if err != nil {
		t.Fatalf("read %s: %v", ocrPositionsName, err)
	}
	summary, err := os.ReadFile(filepath.Join(outDir, ocrSubtitlePositionsName))
	if err != nil {
		t.Fatalf("read %s: %v", ocrSubtitlePositionsName, err)
	}
	t.Logf("%s head:\n%s", ocrPositionsName, truncateTest(string(positions), 800))
	t.Logf("%s: %s", ocrSubtitlePositionsName, string(summary))
}

func truncateTest(text string, limit int) string {
	if len(text) > limit {
		return text[:limit]
	}
	return text
}
