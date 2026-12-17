package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

func translateAdapter() modeladapter.Adapter {
	return modeladapter.Adapter{
		ID:       "translate.default",
		Slot:     "translate",
		ModelID:  "flashhub/translate:1.0.0",
		Endpoint: "chat",
		Request: modeladapter.RequestRule{
			SystemPromptFile: "translate_prompts/{{language}}.md",
			UserTemplate:     "{{texts}}",
			Parameters:       map[string]any{"temperature": 0.2},
		},
		Response: modeladapter.ResponseRule{Type: "text", Path: "choices.0.message.content", Trim: true},
	}
}

const sampleSRT = "1\n00:00:00,000 --> 00:00:01,000\nHello world.\n\n2\n00:00:01,500 --> 00:00:02,500\nSecond line.\n"

func TestParseSourceSRT(t *testing.T) {
	segments, err := parseSourceSRT([]byte(sampleSRT))
	if err != nil {
		t.Fatalf("parseSourceSRT: %v", err)
	}
	if len(segments) != 2 {
		t.Fatalf("segments = %d", len(segments))
	}
	if segments[0].startMs != 0 || segments[0].endMs != 1000 || segments[0].text != "Hello world." {
		t.Fatalf("segment[0] = %+v", segments[0])
	}
	if segments[1].startMs != 1500 || segments[1].endMs != 2500 {
		t.Fatalf("segment[1] = %+v", segments[1])
	}
}

func TestBuildTextsJSON(t *testing.T) {
	segments := []translateSegment{{startMs: 0, endMs: 1000, text: "Hi"}}
	raw, err := buildTextsJSON(segments)
	if err != nil {
		t.Fatalf("buildTextsJSON: %v", err)
	}
	var items []map[string]any
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(items) != 1 || items[0]["start"].(float64) != 0 || items[0]["text"] != "Hi" {
		t.Fatalf("items = %v", items)
	}
}

func TestParseTranslation(t *testing.T) {
	source := []translateSegment{{startMs: 0, endMs: 1000, text: "Hello"}, {startMs: 1500, endMs: 2500, text: "Bye"}}
	raw := "```json\n[{\"start\":0,\"end\":1000,\"text\":\"你好\"},{\"start\":1500,\"end\":2500,\"text\":\"再见\"}]\n```"
	translated, err := parseTranslation(raw, source)
	if err != nil {
		t.Fatalf("parseTranslation: %v", err)
	}
	if translated[0].text != "你好" || translated[1].text != "再见" {
		t.Fatalf("translated = %+v", translated)
	}
	if translated[0].startMs != 0 || translated[1].endMs != 2500 {
		t.Fatalf("timestamps must come from source: %+v", translated)
	}
}

func TestParseTranslationCountMismatch(t *testing.T) {
	source := []translateSegment{{startMs: 0, endMs: 1000, text: "a"}}
	if _, err := parseTranslation("[]", source); err == nil {
		t.Fatal("expected count mismatch error")
	}
}

func TestTranslateSRTEndToEnd(t *testing.T) {
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "source.srt")
	if err := os.WriteFile(sourcePath, []byte(sampleSRT), 0o600); err != nil {
		t.Fatal(err)
	}
	promptPath := filepath.Join(dir, "translate_prompts", "french.md")
	_ = os.MkdirAll(filepath.Dir(promptPath), 0o700)
	_ = os.WriteFile(promptPath, []byte("translate"), 0o600)

	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{\"choices\":[{\"message\":{\"content\":\"```json\\n[{\\\"start\\\":0,\\\"end\\\":1000,\\\"text\\\":\\\"Bonjour.\\\"},{\\\"start\\\":1500,\\\"end\\\":2500,\\\"text\\\":\\\"Deuxième.\\\"}]\\n```\"}}]}")
	}))
	defer server.Close()

	client := New(server.URL, "", WithPromptRoot(dir))
	srt, err := client.TranslateSRT(context.Background(), translateAdapter(), sourcePath, "fr")
	if err != nil {
		t.Fatalf("TranslateSRT: %v", err)
	}
	if !strings.Contains(srt, "Bonjour.") || !strings.Contains(srt, "Deuxième.") {
		t.Fatalf("srt = %q", srt)
	}
	if !strings.Contains(srt, "00:00:00,000 --> 00:00:01,000") {
		t.Fatalf("timing missing: %q", srt)
	}
	// 提示词文件名用 code→name 映射（fr→french）。
	messages := body["messages"].([]any)
	system := messages[0].(map[string]any)["content"].(string)
	if system != "translate" {
		t.Fatalf("system content = %q", system)
	}
}

func TestTranslatePromptName(t *testing.T) {
	if translatePromptName("fr") != "french" || translatePromptName("zh-CN") != "chinese" {
		t.Fatalf("prompt name mapping wrong")
	}
	if translatePromptName("xx") != "xx" {
		t.Fatalf("unknown code should pass through")
	}
}

func TestChunkSegments(t *testing.T) {
	segs := make([]translateSegment, 0, 100)
	for i := 0; i < 100; i++ {
		segs = append(segs, translateSegment{startMs: int64(i), endMs: int64(i + 1), text: strings.Repeat("x", 60)})
	}
	batches := chunkSegments(segs)
	if len(batches) < 2 {
		t.Fatalf("expected multiple batches, got %d", len(batches))
	}
	total := 0
	for _, b := range batches {
		if len(b) == 0 || len(b) > translateChunkMaxLines {
			t.Fatalf("bad batch size %d", len(b))
		}
		chars := 0
		for _, s := range b {
			chars += len(s.text)
		}
		// 单条即超预算时才允许单批超限（这里 60<1000，不应发生）。
		if chars > translateChunkMaxChars {
			t.Fatalf("batch chars %d exceeds %d", chars, translateChunkMaxChars)
		}
		total += len(b)
	}
	if total != len(segs) {
		t.Fatalf("segments lost: %d != %d", total, len(segs))
	}
}

// 多条的批被截断（返回条数不足）时，应自动二分到单条仍能整体成功。
func TestTranslateSRTSplitsTruncatedBatch(t *testing.T) {
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "source.srt")
	src := "1\n00:00:00,000 --> 00:00:01,000\nA\n\n2\n00:00:01,000 --> 00:00:02,000\nB\n\n3\n00:00:02,000 --> 00:00:03,000\nC\n"
	if err := os.WriteFile(sourcePath, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		msgs := body["messages"].([]any)
		content := msgs[len(msgs)-1].(map[string]any)["content"].(string)
		var texts []map[string]any
		_ = json.Unmarshal([]byte(content), &texts)
		// 模拟截断：多于 1 条时只返回 1 条（条数不符会触发分批自愈）。
		n := len(texts)
		if n > 1 {
			n = 1
		}
		items := make([]map[string]any, 0, n)
		for i := 0; i < n; i++ {
			items = append(items, map[string]any{"start": texts[i]["start"], "end": texts[i]["end"], "text": "T"})
		}
		raw, _ := json.Marshal(items)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": string(raw)}}},
		})
	}))
	defer server.Close()

	adapter := modeladapter.Adapter{
		ID: "translate.default", Slot: "translate", ModelID: "m", Endpoint: "chat",
		Request:  modeladapter.RequestRule{SystemPrompt: "sys", UserTemplate: "{{texts}}"},
		Response: modeladapter.ResponseRule{Type: "text", Path: "choices.0.message.content", Trim: true},
	}
	srt, err := New(server.URL, "").TranslateSRT(context.Background(), adapter, sourcePath, "fr")
	if err != nil {
		t.Fatalf("TranslateSRT: %v", err)
	}
	if strings.Count(srt, "-->") != 3 {
		t.Fatalf("expected 3 cues, got srt=%q", srt)
	}
}
