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

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/execadapter"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

func asrRegistry() *modeladapter.Registry {
	return modeladapter.NewRegistry(modeladapter.Rules{
		Version: 1,
		Adapters: []modeladapter.Adapter{
			{
				ID:       "asr.qwen3",
				Slot:     "asr",
				ModelID:  "asr/qwen3_asr:1.0.2",
				Endpoint: "audio_transcription",
				Request: modeladapter.RequestRule{
					Audio:      &modeladapter.AudioRule{Format: "wav", SampleRate: 16000, Language: "{{language}}"},
					Parameters: map[string]any{"response_format": "verbose_json"},
				},
				Response: modeladapter.ResponseRule{Type: "json", Fields: map[string]string{"text": "text", "segments": "segments"}},
				Limits:   modeladapter.Limits{ContextWindow: 1, MaxConcurrent: 1, TimeoutMs: 120000},
				Errors:   map[string]string{},
			},
		},
	})
}

type stubFallback struct {
	exec func(ctx context.Context, req execadapter.Request) execadapter.Result
}

func (s stubFallback) Execute(ctx context.Context, req execadapter.Request, _ execadapter.ProgressFunc, _ execadapter.LogFunc) execadapter.Result {
	return s.exec(ctx, req)
}

func TestExecutorWritesSRT(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(1 << 20)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"language":"en","text":"Hello world.","segments":[{"start":0.0,"end":1.2,"text":"Hello world."}]}`)
	}))
	defer server.Close()

	dir := t.TempDir()
	audioPath := filepath.Join(dir, "in.wav")
	if err := os.WriteFile(audioPath, []byte("fake-audio"), 0o600); err != nil {
		t.Fatal(err)
	}

	executor := NewExecutor(New(server.URL, ""), asrRegistry())
	outputDir := filepath.Join(dir, "out")
	req := execadapter.Request{
		Workspace: "ws", ServerEpoch: 1, TaskID: "t1", StepID: "s1", Attempt: 1,
		Adapter:   execadapter.ComponentRef{ID: "asr", Digest: "d"},
		Params:    map[string]any{"input": audioPath, "language": "en"},
		OutputDir: outputDir,
	}
	result := executor.Execute(context.Background(), req, nil, nil)
	if result.Error != nil || result.TransportErr != nil {
		t.Fatalf("result error = %+v / %v", result.Error, result.TransportErr)
	}
	if result.OutputDir != outputDir {
		t.Fatalf("outputDir = %q", result.OutputDir)
	}
	if len(result.Outputs) != 1 || result.Outputs[0].RelPath != "source.srt" {
		t.Fatalf("outputs = %+v", result.Outputs)
	}
	data, err := os.ReadFile(filepath.Join(outputDir, "source.srt"))
	if err != nil {
		t.Fatalf("read srt: %v", err)
	}
	if !strings.Contains(string(data), "Hello world.") {
		t.Fatalf("srt = %q", data)
	}
}

func TestExecutorRejectsUnhandledAdapter(t *testing.T) {
	executor := NewExecutor(New("", ""), asrRegistry())
	req := execadapter.Request{
		Workspace: "ws", ServerEpoch: 1, TaskID: "t1", StepID: "s1", Attempt: 1,
		Adapter: execadapter.ComponentRef{ID: "flashcli", Digest: "d"},
	}
	result := executor.Execute(context.Background(), req, nil, nil)
	if result.Error == nil || result.Error.Code != string(domain.ErrorCodeInvalidRequest) {
		t.Fatalf("error = %+v", result.Error)
	}
}

func TestExecutorMapsGatewayError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"code":"server_busy","message":"queue full"}}`)
	}))
	defer server.Close()

	dir := t.TempDir()
	audioPath := filepath.Join(dir, "in.wav")
	_ = os.WriteFile(audioPath, []byte("x"), 0o600)

	executor := NewExecutor(New(server.URL, ""), asrRegistry())
	req := execadapter.Request{
		Workspace: "ws", ServerEpoch: 1, TaskID: "t1", StepID: "s1", Attempt: 1,
		Adapter: execadapter.ComponentRef{ID: "asr"},
		Params:  map[string]any{"input": audioPath},
	}
	result := executor.Execute(context.Background(), req, nil, nil)
	if result.Error == nil {
		t.Fatal("expected error")
	}
	if result.Error.Code != string(domain.ErrorCodeCapabilityUnverified) {
		t.Fatalf("code = %s", result.Error.Code)
	}
	if !result.Error.Retryable {
		t.Fatal("server_busy should be retryable")
	}
}

func TestRouterFallsBackForNonASR(t *testing.T) {
	calls := 0
	fallback := stubFallback{exec: func(ctx context.Context, req execadapter.Request) execadapter.Result {
		calls++
		return execadapter.Result{OutputDir: req.OutputDir}
	}}
	router := NewRouter(NewExecutor(New("", ""), asrRegistry()), fallback)

	req := execadapter.Request{
		Workspace: "ws", ServerEpoch: 1, TaskID: "t1", StepID: "s1", Attempt: 1,
		Adapter: execadapter.ComponentRef{ID: "flashcli"},
	}
	router.Execute(context.Background(), req, nil, nil)
	if calls != 1 {
		t.Fatalf("fallback calls = %d", calls)
	}
}

func TestRouterRoutesASRToHTTP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"text":"hi","segments":[{"start":0.0,"end":0.2,"text":"hi"}]}`)
	}))
	defer server.Close()

	dir := t.TempDir()
	audioPath := filepath.Join(dir, "in.wav")
	_ = os.WriteFile(audioPath, []byte("x"), 0o600)

	fallback := stubFallback{exec: func(ctx context.Context, req execadapter.Request) execadapter.Result {
		t.Fatal("fallback should not be called for asr")
		return execadapter.Result{}
	}}
	router := NewRouter(NewExecutor(New(server.URL, ""), asrRegistry()), fallback)

	req := execadapter.Request{
		Workspace: "ws", ServerEpoch: 1, TaskID: "t1", StepID: "s1", Attempt: 1,
		Adapter:   execadapter.ComponentRef{ID: "asr"},
		Params:    map[string]any{"input": audioPath},
		OutputDir: filepath.Join(dir, "out"),
	}
	result := router.Execute(context.Background(), req, nil, nil)
	if result.Error != nil || result.TransportErr != nil {
		t.Fatalf("result error = %+v / %v", result.Error, result.TransportErr)
	}
	if len(result.Outputs) != 1 {
		t.Fatalf("outputs = %+v", result.Outputs)
	}
}

func voiceCloneAdapter() modeladapter.Adapter {
	return modeladapter.Adapter{
		ID:       "voice_clone.omnivoice",
		Slot:     "voice-clone",
		ModelID:  "tts/omnivoice_flashrt:1.0.3",
		Endpoint: "audio_speech",
		Request: modeladapter.RequestRule{
			Speech: &modeladapter.SpeechRule{
				Input:          "{{text}}",
				ReferenceAudio: "{{voice_path}}",
				ReferenceText:  "{{original_text}}",
				Language:       "{{language}}",
				ResponseFormat: "wav",
			},
		},
		Response: modeladapter.ResponseRule{Type: "audio", AudioEncoding: "binary"},
	}
}

func TestIsHandledVoiceClone(t *testing.T) {
	if !isHandled("voice_clone", map[string]any{"text": "x"}) {
		t.Fatal("segment clone should be handled")
	}
	if isHandled("voice_clone", map[string]any{"op": "script"}) {
		t.Fatal("script clone should not be handled")
	}
	if isHandled("voice_clone", map[string]any{}) {
		t.Fatal("full-dub (no text) should not be handled")
	}
}

func TestExecutorVoiceCloneSegment(t *testing.T) {
	var sentReference string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/speech" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sentReference, _ = body["reference_audio"].(string)
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write([]byte("RIFF-fake-audio"))
	}))
	defer server.Close()

	dir := t.TempDir()
	refWAV := makePCMWAV(t, 16000, 1, 2.0)
	registry := modeladapter.NewRegistry(modeladapter.Rules{Version: 1, Adapters: []modeladapter.Adapter{voiceCloneAdapter()}})
	executor := NewExecutor(New(server.URL, ""), registry)
	req := execadapter.Request{
		Workspace: "ws", ServerEpoch: 1, TaskID: "t1", StepID: "s1", Attempt: 1,
		Adapter:   execadapter.ComponentRef{ID: "voice_clone"},
		Params: map[string]any{
			"text": "你好", "voice_path": refWAV, "original_text": "hello",
			"language": "zh-CN", "out": "candidate.wav", "start_ms": int64(0), "end_ms": int64(1000),
		},
		OutputDir: filepath.Join(dir, "out"),
	}
	result := executor.Execute(context.Background(), req, nil, nil)
	if result.Error != nil || result.TransportErr != nil {
		t.Fatalf("result error = %+v / %v", result.Error, result.TransportErr)
	}
	if len(result.Outputs) != 1 || result.Outputs[0].RelPath != "candidate.wav" {
		t.Fatalf("outputs = %+v", result.Outputs)
	}
	data, err := os.ReadFile(filepath.Join(dir, "out", "candidate.wav"))
	if err != nil {
		t.Fatalf("read audio: %v", err)
	}
	if string(data) != "RIFF-fake-audio" {
		t.Fatalf("audio = %q", data)
	}
	// 参考音频应是切片后的 ref-slice.wav，而非完整 voice_path。
	if sentReference == refWAV || filepath.Base(sentReference) != "ref-slice.wav" {
		t.Fatalf("reference_audio = %q, want ref-slice.wav", sentReference)
	}
}

func separationAdapter() modeladapter.Adapter {
	return modeladapter.Adapter{
		ID:       "separation.melband",
		Slot:     "separation",
		ModelID:  "xym/melband-roformer:1.0.10",
		Endpoint: "audio_separations",
		Request: modeladapter.RequestRule{
			Parameters: map[string]any{
				"audio_path":       "{{input}}",
				"stems":            []any{"voice", "ambience"},
				"output_format":    "wav",
				"output_directory": "{{output_directory}}",
			},
		},
		Response: modeladapter.ResponseRule{Type: "json", Fields: map[string]string{"stems": "output.stems"}},
	}
}

func TestExecutorSeparate(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	_ = os.MkdirAll(outDir, 0o700)
	_ = os.WriteFile(filepath.Join(outDir, "voice.wav"), []byte("VOICE"), 0o600)
	_ = os.WriteFile(filepath.Join(outDir, "ambience.wav"), []byte("AMBIENCE-AUDIO"), 0o600)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/separations" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "audio.separation",
			"status": "completed",
			"output": map[string]any{"stems": []map[string]any{
				{"type": "voice", "format": "wav", "path": filepath.Join(outDir, "voice.wav")},
				{"type": "ambience", "format": "wav", "path": filepath.Join(outDir, "ambience.wav")},
			}},
		})
	}))
	defer server.Close()

	audioPath := filepath.Join(dir, "in.wav")
	_ = os.WriteFile(audioPath, []byte("src"), 0o600)

	registry := modeladapter.NewRegistry(modeladapter.Rules{Version: 1, Adapters: []modeladapter.Adapter{separationAdapter()}})
	executor := NewExecutor(New(server.URL, ""), registry)
	req := execadapter.Request{
		Workspace: "ws", ServerEpoch: 1, TaskID: "t1", StepID: "s1", Attempt: 1,
		Adapter:   execadapter.ComponentRef{ID: "separate"},
		Params:    map[string]any{"input": audioPath},
		OutputDir: outDir,
	}
	result := executor.Execute(context.Background(), req, nil, nil)
	if result.Error != nil || result.TransportErr != nil {
		t.Fatalf("result error = %+v / %v", result.Error, result.TransportErr)
	}
	if len(result.Outputs) != 2 {
		t.Fatalf("outputs = %+v", result.Outputs)
	}
	roles := map[string]string{}
	for _, out := range result.Outputs {
		roles[out.RelPath] = out.Media["role"].(string)
	}
	if roles["voice.wav"] != "vocals" || roles["ambience.wav"] != "background" {
		t.Fatalf("roles = %v", roles)
	}
}
