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
	"time"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/logging"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

func chatAdapter() modeladapter.Adapter {
	return modeladapter.Adapter{
		ID:       "translate.default",
		Slot:     "translate",
		ModelID:  "flashhub/translate-model:1.0.0",
		Endpoint: "chat",
		Request: modeladapter.RequestRule{
			SystemPrompt: "translate to {{language}}",
			UserTemplate: "{{texts}}",
			Parameters:   map[string]any{"temperature": 0.2},
		},
		Response: modeladapter.ResponseRule{Type: "text", Path: "choices.0.message.content", Trim: true},
		Limits:   modeladapter.Limits{ContextWindow: 8192, MaxConcurrent: 1, TimeoutMs: 120000},
		Errors:   map[string]string{"rate_limit_error": "RESOURCE_EXHAUSTED"},
	}
}

func TestChatBuildsJSONWithModelInBody(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		if r.URL.RawQuery != "" {
			t.Fatalf("unexpected query %q", r.URL.RawQuery)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"  hello "}}]}`)
	}))
	defer server.Close()

	client := New(server.URL, "")
	result, err := client.Invoke(context.Background(), chatAdapter(), Input{Values: map[string]string{"language": "ja", "texts": "a\nb"}})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if result.Text != "hello" {
		t.Fatalf("text = %q", result.Text)
	}
	if got["model"] != "flashhub/translate-model:1.0.0" {
		t.Fatalf("model = %v", got["model"])
	}
	if got["temperature"] != 0.2 {
		t.Fatalf("temperature = %v", got["temperature"])
	}
	messages := got["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("messages = %v", messages)
	}
	system := messages[0].(map[string]any)
	if system["role"] != "system" || system["content"] != "translate to ja" {
		t.Fatalf("system = %v", system)
	}
	user := messages[1].(map[string]any)
	if user["content"] != "a\nb" {
		t.Fatalf("user = %v", user)
	}
}

func TestChatReadsSystemPromptFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "translate_prompts", "en.md"), []byte("you are a translator"), 0o600); err != nil {
		t.Skipf("mkdir skipped: %v", err)
	}
	_ = os.MkdirAll(filepath.Join(dir, "translate_prompts"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "translate_prompts", "en.md"), []byte("you are a translator"), 0o600)

	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer server.Close()

	adapter := chatAdapter()
	adapter.Request = modeladapter.RequestRule{
		SystemPromptFile: "translate_prompts/{{language}}.md",
		UserTemplate:     "{{texts}}",
	}
	client := New(server.URL, "", WithPromptRoot(dir))
	_, err := client.Invoke(context.Background(), adapter, Input{Values: map[string]string{"language": "en", "texts": "x"}})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	messages := got["messages"].([]any)
	if messages[0].(map[string]any)["content"] != "you are a translator" {
		t.Fatalf("system content = %v", messages[0])
	}
}

func TestCustomPathUsesQueryModel(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/ocr" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		if r.URL.Query().Get("model") != "aodianyun/paddleocr_v6:1.0.3" {
			t.Fatalf("query model = %q", r.URL.Query().Get("model"))
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"ocr.result","images":[{"text":"A\nB"}]}`)
	}))
	defer server.Close()

	adapter := modeladapter.Adapter{
		ID:       "ocr.paddleocr_v6",
		Slot:     "ocr",
		ModelID:  "aodianyun/paddleocr_v6:1.0.3",
		Endpoint: "ocr",
		Request: modeladapter.RequestRule{
			Images: []string{"{{image.path}}"},
			Extra:  map[string]any{"ocr": map[string]any{"format": "json"}},
		},
		Response: modeladapter.ResponseRule{Type: "json", Fields: map[string]string{"text": "images.0.text"}},
	}
	client := New(server.URL, "")
	result, err := client.Invoke(context.Background(), adapter, Input{Values: map[string]string{"image.path": "/data/p.png"}})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if _, hasModel := body["model"]; hasModel {
		t.Fatalf("custom body must not contain model: %v", body)
	}
	if body["images"].([]any)[0] != "/data/p.png" {
		t.Fatalf("images = %v", body["images"])
	}
	if result.Object["text"] != "A\nB" {
		t.Fatalf("text = %v", result.Object["text"])
	}
}

func TestAudioSpeechReturnsBinary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/speech" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write([]byte{0x52, 0x49, 0x46, 0x46})
	}))
	defer server.Close()

	adapter := modeladapter.Adapter{
		ID:       "voice_clone.omnivoice",
		Slot:     "voice-clone",
		ModelID:  "tts/omnivoice_flashrt:1.0.3",
		Endpoint: "audio_speech",
		Request: modeladapter.RequestRule{
			Speech: &modeladapter.SpeechRule{
				Input:          "{{segment.text}}",
				ReferenceAudio: "{{segment.voice_url}}",
				ResponseFormat: "wav",
			},
		},
		Response: modeladapter.ResponseRule{Type: "audio", AudioEncoding: "binary"},
	}
	client := New(server.URL, "")
	result, err := client.Invoke(context.Background(), adapter, Input{Values: map[string]string{"segment.text": "hello", "segment.voice_url": "http://x/ref.wav"}})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if string(result.Audio) != "RIFF" || result.MediaType != "audio/wav" {
		t.Fatalf("audio = %q, media = %q", result.Audio, result.MediaType)
	}
}

func TestAudioTranscriptionMultipart(t *testing.T) {
	dir := t.TempDir()
	audioPath := filepath.Join(dir, "in.wav")
	if err := os.WriteFile(audioPath, []byte("fake-wav-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/transcriptions" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		_ = r.ParseMultipartForm(1 << 20)
		if r.FormValue("model") != "asr/whisper" {
			t.Fatalf("model = %q", r.FormValue("model"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"text":"transcribed"}`)
	}))
	defer server.Close()

	adapter := modeladapter.Adapter{
		ID:       "asr.default",
		Slot:     "asr",
		ModelID:  "asr/whisper",
		Endpoint: "audio_transcription",
		Request: modeladapter.RequestRule{
			Audio:      &modeladapter.AudioRule{Format: "wav", SampleRate: 16000},
			Parameters: map[string]any{"response_format": "verbose_json"},
		},
		Response: modeladapter.ResponseRule{Type: "text", Path: "text"},
	}
	client := New(server.URL, "")
	result, err := client.Invoke(context.Background(), adapter, Input{Files: map[string]string{"file": audioPath}})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if result.Text != "transcribed" {
		t.Fatalf("text = %q", result.Text)
	}
}

func TestErrorMappingAdapterPriorityAndRetryAfter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"busy","type":"rate_limit_error","code":"rate_limit_error"}}`)
	}))
	defer server.Close()

	adapter := chatAdapter()
	client := New(server.URL, "")
	_, err := client.Invoke(context.Background(), adapter, Input{})
	callErr, ok := err.(*CallError)
	if !ok {
		t.Fatalf("expected *CallError, got %T: %v", err, err)
	}
	if callErr.Code != domain.ErrorCodeResourceExhausted {
		t.Fatalf("code = %s", callErr.Code)
	}
	if !callErr.Retryable || callErr.RetryAfter != 7*time.Second {
		t.Fatalf("retryable=%v retryAfter=%v", callErr.Retryable, callErr.RetryAfter)
	}
}

func TestErrorMappingBuiltinModelNotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"code":"model_not_found","message":"missing"}}`)
	}))
	defer server.Close()

	adapter := chatAdapter()
	_, err := New(server.URL, "").Invoke(context.Background(), adapter, Input{})
	callErr, ok := err.(*CallError)
	if !ok {
		t.Fatalf("expected *CallError, got %T", err)
	}
	if callErr.Code != domain.ErrorCodeModelNotInstalled {
		t.Fatalf("code = %s", callErr.Code)
	}
	if callErr.Retryable {
		t.Fatalf("model_not_found should not be retryable")
	}
}

func TestErrorMappingRequestTimeoutIsModelTimeout(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusGatewayTimeout)
		_, _ = io.WriteString(w, `{"error":{"code":"request_timeout","message":"the non-gated request exceeded its timeout","type":"server_error"}}`)
	}))
	defer server.Close()

	_, err := New(server.URL, "").Invoke(context.Background(), chatAdapter(), Input{})
	callErr, ok := err.(*CallError)
	if !ok {
		t.Fatalf("expected *CallError, got %T: %v", err, err)
	}
	if callErr.Code != domain.ErrorCode(domain.ExecCodeGatewayTimeout) {
		t.Fatalf("code = %s, want %s", callErr.Code, domain.ExecCodeGatewayTimeout)
	}
	if callErr.MessageKey != "task.model_timeout" || !callErr.Retryable {
		t.Fatalf("message_key=%q retryable=%v", callErr.MessageKey, callErr.Retryable)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (timeout must not auto-replay)", calls)
	}
}

func TestInvokeTimesOutHungHTTPRequest(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer func() {
		close(release)
		server.Close()
	}()

	adapter := chatAdapter()
	adapter.Limits.TimeoutMs = 80
	start := time.Now()
	_, err := New(server.URL, "").Invoke(context.Background(), adapter, Input{})
	callErr, ok := err.(*CallError)
	if !ok {
		t.Fatalf("expected *CallError, got %T: %v", err, err)
	}
	if callErr.Code != domain.ErrorCode(domain.ExecCodeGatewayTimeout) {
		t.Fatalf("code = %s, want %s", callErr.Code, domain.ExecCodeGatewayTimeout)
	}
	if callErr.MessageKey != "task.model_timeout" || !callErr.Retryable {
		t.Fatalf("message_key=%q retryable=%v", callErr.MessageKey, callErr.Retryable)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("hung request took %s, timeout_ms was not applied", elapsed)
	}
}

func TestExpandLeavesUnknownPlaceholders(t *testing.T) {
	got := expand("{{a}}/{{b}}", map[string]string{"a": "x"})
	if got != "x/{{b}}" {
		t.Fatalf("expand = %q", got)
	}
}

func TestExtractPath(t *testing.T) {
	doc := map[string]any{
		"choices": []any{
			map[string]any{"message": map[string]any{"content": "hi"}},
		},
	}
	if extractPath(doc, "choices.0.message.content") != "hi" {
		t.Fatalf("extractPath failed")
	}
}

func TestAuthorizationHeader(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Fatalf("auth = %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer server.Close()

	client := New(server.URL, "secret")
	_, err := client.Invoke(context.Background(), chatAdapter(), Input{})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
}

func TestSeparationQueryModelAndBody(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/separations" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		if r.URL.Query().Get("model") != "xym/melband-roformer:1.0.10" {
			t.Fatalf("query model = %q", r.URL.Query().Get("model"))
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"audio.separation","status":"completed","output":{"stems":[{"type":"voice"}]}}`)
	}))
	defer server.Close()

	adapter := modeladapter.Adapter{
		ID:       "separation.melband",
		Slot:     "separation",
		ModelID:  "xym/melband-roformer:1.0.10",
		Endpoint: "audio_separations",
		Request: modeladapter.RequestRule{
			Parameters: map[string]any{
				"stems":            []any{"voice", "ambience"},
				"output_format":    "wav",
				"output_directory": "{{output_directory}}",
			},
		},
		Response: modeladapter.ResponseRule{Type: "json", Fields: map[string]string{"stems": "output.stems"}},
	}
	client := New(server.URL, "")
	_, err := client.Invoke(context.Background(), adapter, Input{Values: map[string]string{"output_directory": "/data/out"}})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if _, hasModel := body["model"]; hasModel {
		t.Fatalf("body must not contain model: %v", body)
	}
	if body["output_directory"] != "/data/out" {
		t.Fatalf("output_directory = %v", body["output_directory"])
	}
}

func TestDefaultBaseURL(t *testing.T) {
	if New("", "").baseURL != DefaultBaseURL {
		t.Fatalf("baseURL = %q", New("", "").baseURL)
	}
	if New("http://127.0.0.1:8790/", "").baseURL != "http://127.0.0.1:8790" {
		t.Fatalf("trailing slash not trimmed")
	}
}

func TestUnsupportedEndpoint(t *testing.T) {
	adapter := chatAdapter()
	adapter.Endpoint = "nope"
	_, err := New("", "").Invoke(context.Background(), adapter, Input{})
	if err == nil || !strings.Contains(err.Error(), "unsupported endpoint") {
		t.Fatalf("err = %v", err)
	}
}

func TestAudioTranscriptionArrayParamsUseBrackets(t *testing.T) {
	dir := t.TempDir()
	audioPath := filepath.Join(dir, "in.wav")
	_ = os.WriteFile(audioPath, []byte("fake"), 0o600)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(1 << 20)
		if got := r.MultipartForm.Value["timestamp_granularities[]"]; len(got) != 1 || got[0] != "segment" {
			t.Fatalf("timestamp_granularities[] = %v", got)
		}
		if r.FormValue("timestamp_granularities") != "" {
			t.Fatalf("unexpected non-bracket field")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"text":"hi","segments":[{"start":0.0,"end":1.0,"text":"hi"}]}`)
	}))
	defer server.Close()

	adapter := modeladapter.Adapter{
		ID: "asr.qwen3", Slot: "asr", ModelID: "aodianyun/qwen3-asr-1.7b", Endpoint: "audio_transcription",
		Request: modeladapter.RequestRule{
			Audio:      &modeladapter.AudioRule{Format: "wav", SampleRate: 16000},
			Parameters: map[string]any{"response_format": "verbose_json", "timestamp_granularities": []any{"segment"}},
		},
		Response: modeladapter.ResponseRule{Type: "json", Fields: map[string]string{"text": "text", "segments": "segments"}},
	}
	_, err := New(server.URL, "").Invoke(context.Background(), adapter, Input{Files: map[string]string{"file": audioPath}})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
}

func TestInvokeRetriesTransientPreparing(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"code":"model_preparing","message":"preloading"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"text":"ok","segments":[{"start":0.0,"end":1.0,"text":"ok"}]}`)
	}))
	defer server.Close()

	adapter := modeladapter.Adapter{
		ID: "asr.qwen3", Slot: "asr", ModelID: "aodianyun/qwen3-asr-1.7b", Endpoint: "audio_transcription",
		Request:  modeladapter.RequestRule{Audio: &modeladapter.AudioRule{Format: "wav", SampleRate: 16000}},
		Response: modeladapter.ResponseRule{Type: "json", Fields: map[string]string{"text": "text", "segments": "segments"}},
		Limits:   modeladapter.Limits{TimeoutMs: 5000},
	}
	dir := t.TempDir()
	audioPath := filepath.Join(dir, "in.wav")
	_ = os.WriteFile(audioPath, []byte("fake"), 0o600)

	result, err := New(server.URL, "").Invoke(context.Background(), adapter, Input{Files: map[string]string{"file": audioPath}})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if result.Text != "" || result.Object["text"] != "ok" {
		t.Fatalf("result = %+v", result)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 (retry)", calls)
	}
}

func TestAuthHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Fatalf("Authorization = %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("X-Flashcli-Token") != "secret" {
			t.Fatalf("X-Flashcli-Token = %q", r.Header.Get("X-Flashcli-Token"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer server.Close()

	adapter := modeladapter.Adapter{
		ID: "translate.default", Slot: "translate", ModelID: "Tencent-Hunyuan/Hy-MT2-7B", Endpoint: "chat",
		Request:  modeladapter.RequestRule{UserTemplate: "{{texts}}"},
		Response: modeladapter.ResponseRule{Type: "text", Path: "choices.0.message.content"},
	}
	_, err := New(server.URL, "secret").Invoke(context.Background(), adapter, Input{Values: map[string]string{"texts": "hi"}})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
}

// TestTranslateFlashserverPaths 验证发往 WSL flashserver 的盘符绝对路径被翻译成
// /mnt/<drive>/...，而非路径取值（language/texts）保持原样不被误伤。
func TestTranslateFlashserverPaths(t *testing.T) {
	in := map[string]string{
		"input":            `C:\Users\Administrator\media\x.wav`,
		"output_directory": `D:\work\task-1\attempt-1`,
		"language":         "zh",
		"texts":            `["带\\斜杠的文本","b"]`,
		"posix":            "/mnt/c/already/wsl",
	}
	out := translateFlashserverPaths(in)
	if out["input"] != "/mnt/c/Users/Administrator/media/x.wav" {
		t.Fatalf("input = %q", out["input"])
	}
	if out["output_directory"] != "/mnt/d/work/task-1/attempt-1" {
		t.Fatalf("output_directory = %q", out["output_directory"])
	}
	if out["language"] != "zh" {
		t.Fatalf("language changed: %q", out["language"])
	}
	if out["texts"] != in["texts"] {
		t.Fatalf("texts corrupted: %q", out["texts"])
	}
	if out["posix"] != "/mnt/c/already/wsl" {
		t.Fatalf("posix changed: %q", out["posix"])
	}
}

// TestSeparationWSLPathTranslation 验证 WSL 模式对所有槽位统一的路径双向翻译：
// 开启时出站盘符路径→/mnt、入站 /mnt→盘符；关闭（原生同宿主）时原样透传。
func TestSeparationWSLPathTranslation(t *testing.T) {
	adapter := modeladapter.Adapter{
		ID:       "separation.melband",
		Slot:     "separation",
		ModelID:  "xym/melband-roformer:1.0.10",
		Endpoint: "audio_separations",
		Request: modeladapter.RequestRule{
			Parameters: map[string]any{
				"input":            "{{input}}",
				"output_directory": "{{output_directory}}",
			},
		},
		Response: modeladapter.ResponseRule{Type: "json", Fields: map[string]string{"stems": "output.stems"}},
	}
	cases := []struct {
		name      string
		wsl       bool
		wantInput string
		wantOut   string
		wantStem  string
	}{
		{name: "wsl", wsl: true, wantInput: "/mnt/c/a/x.wav", wantOut: "/mnt/c/out", wantStem: `D:\work\task\vocals.wav`},
		{name: "native", wsl: false, wantInput: `C:\a\x.wav`, wantOut: `C:\out`, wantStem: "/mnt/d/work/task/vocals.wav"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&body)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"output":{"stems":[{"type":"voice","path":"/mnt/d/work/task/vocals.wav"}]}}`)
			}))
			defer server.Close()

			client := New(server.URL, "", WithWSLPaths(tc.wsl))
			result, err := client.Invoke(context.Background(), adapter, Input{Values: map[string]string{
				"input":            `C:\a\x.wav`,
				"output_directory": `C:\out`,
			}})
			if err != nil {
				t.Fatalf("Invoke: %v", err)
			}
			if body["input"] != tc.wantInput {
				t.Fatalf("request input = %v, want %v", body["input"], tc.wantInput)
			}
			if body["output_directory"] != tc.wantOut {
				t.Fatalf("request output_directory = %v, want %v", body["output_directory"], tc.wantOut)
			}
			stems, _ := result.Object["stems"].([]any)
			if len(stems) == 0 {
				t.Fatalf("stems missing: %v", result.Object)
			}
			stem, _ := stems[0].(map[string]any)
			if stem["path"] != tc.wantStem {
				t.Fatalf("response stem path = %v, want %v", stem["path"], tc.wantStem)
			}
		})
	}
}

// TestInvokeLogsInterfaceCalls 验证诊断日志能完整还原一次 flashserver 接口调用：
// 请求（request_id/方法/URL/真实请求体）+ 响应（request_id/状态/duration/正文）。
func TestInvokeLogsInterfaceCalls(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "core.log")
	lg, err := logging.New(logging.Options{Path: logPath})
	if err != nil {
		t.Fatalf("logger: %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"output":{"stems":[{"type":"voice","path":"/mnt/d/work/vocals.wav"}]}}`)
	}))
	defer server.Close()

	adapter := modeladapter.Adapter{
		ID:       "separation.melband",
		Slot:     "separation",
		ModelID:  "xym/melband-roformer:1.0.10",
		Endpoint: "audio_separations",
		Request: modeladapter.RequestRule{Parameters: map[string]any{
			"input":            "{{input}}",
			"output_directory": "{{output_directory}}",
		}},
		Response: modeladapter.ResponseRule{Type: "json", Fields: map[string]string{"stems": "output.stems"}},
	}
	client := New(server.URL, "", WithLogger(lg), WithWSLPaths(true))
	if _, err := client.Invoke(context.Background(), adapter, Input{Values: map[string]string{
		"input":            `C:\media\x.wav`,
		"output_directory": `C:\work\t1`,
	}}); err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if err := lg.Close(); err != nil {
		t.Fatalf("close logger: %v", err)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	logs := string(raw)
	for _, want := range []string{
		`"event":"flashcli.request"`,
		`"method":"POST"`,
		`"url":"` + server.URL + `/v1/audio/separations`,
		`/mnt/c/media/x.wav`, // 真实请求体中的 WSL 路径
		`"request_id":`,
		`"event":"flashcli.response"`,
		`"status":200`,
		`"duration_ms":`,
		`/mnt/d/work/vocals.wav`, // 响应正文
	} {
		if !strings.Contains(logs, want) {
			t.Fatalf("log missing %q\n--- log ---\n%s", want, logs)
		}
	}
}
