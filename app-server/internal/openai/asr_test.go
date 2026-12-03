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

func verboseJSONBody(text string, segments []any) string {
	raw, _ := json.Marshal(map[string]any{"language": "en", "text": text, "segments": segments})
	return string(raw)
}

func segment(start, end float64, text string) map[string]any {
	return map[string]any{"start": start, "end": end, "text": text}
}

func TestSRTFromTranscriptionBasic(t *testing.T) {
	fields := map[string]any{
		"text": "Hello world. This is a test.",
		"segments": []any{
			segment(0.0, 1.2, "Hello world."),
			segment(1.5, 2.5, "This is a test."),
		},
	}
	srt, err := srtFromTranscription(fields)
	if err != nil {
		t.Fatalf("srtFromTranscription: %v", err)
	}
	if !strings.Contains(srt, "00:00:00,000 --> 00:00:01,200") {
		t.Fatalf("first cue timing missing:\n%s", srt)
	}
	if !strings.Contains(srt, "Hello world.") {
		t.Fatalf("first cue text missing:\n%s", srt)
	}
	if !strings.Contains(srt, "This is a test.") {
		t.Fatalf("second cue text missing:\n%s", srt)
	}
}

func TestSRTFromTranscriptionEmpty(t *testing.T) {
	if _, err := srtFromTranscription(map[string]any{"text": "", "segments": []any{}}); err == nil {
		t.Fatal("expected empty result error")
	}
}

func TestSRTFromTranscriptionSkipsEmptyText(t *testing.T) {
	fields := map[string]any{
		"segments": []any{
			segment(0.0, 1.0, "   "),
			segment(1.0, 2.0, "Real text"),
		},
	}
	srt, err := srtFromTranscription(fields)
	if err != nil {
		t.Fatalf("srtFromTranscription: %v", err)
	}
	if !strings.Contains(srt, "Real text") || strings.Contains(srt, "00:00:00,000 --> 00:00:01,000") {
		t.Fatalf("unexpected srt:\n%s", srt)
	}
}

func TestTranscribeSRTEndToEnd(t *testing.T) {
	dir := t.TempDir()
	audioPath := filepath.Join(dir, "in.wav")
	if err := os.WriteFile(audioPath, []byte("fake-audio"), 0o600); err != nil {
		t.Fatal(err)
	}

	var language string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/transcriptions" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		_ = r.ParseMultipartForm(1 << 20)
		language = r.FormValue("language")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, verboseJSONBody("Hello world.", []any{
			segment(0.0, 1.2, "Hello world."),
		}))
	}))
	defer server.Close()

	adapter := modeladapter.Adapter{
		ID:       "asr.qwen3",
		Slot:     "asr",
		ModelID:  "aodianyun/qwen3-asr-1.7b",
		Endpoint: "audio_transcription",
		Request: modeladapter.RequestRule{
			Audio:      &modeladapter.AudioRule{Format: "wav", SampleRate: 16000, Language: "{{language}}"},
			Parameters: map[string]any{"response_format": "verbose_json"},
		},
		Response: modeladapter.ResponseRule{Type: "json", Fields: map[string]string{"text": "text", "segments": "segments"}},
	}
	srt, err := New(server.URL, "").TranscribeSRT(context.Background(), adapter, audioPath, "en")
	if err != nil {
		t.Fatalf("TranscribeSRT: %v", err)
	}
	if language != "en" {
		t.Fatalf("language form field = %q", language)
	}
	if !strings.Contains(srt, "Hello world.") {
		t.Fatalf("srt missing text:\n%s", srt)
	}
}

func TestRenderSRTFormatting(t *testing.T) {
	cues := []subtitleCue{
		{start: 0.0, end: 1.5, text: "A"},
		{start: 2.25, end: 3.999, text: "B"},
	}
	srt := renderSRT(cues)
	want := "1\n00:00:00,000 --> 00:00:01,500\nA\n\n2\n00:00:02,250 --> 00:00:03,999\nB\n"
	if srt != want {
		t.Fatalf("renderSRT = %q, want %q", srt, want)
	}
}

func TestFixCuesMonotonic(t *testing.T) {
	cues := fixCues([]subtitleCue{
		{start: 0.0, end: 1.0, text: "A"},
		{start: 0.5, end: 1.5, text: "B"},
	})
	if len(cues) != 2 {
		t.Fatalf("cues = %d", len(cues))
	}
	if toMS(cues[0].end) > toMS(cues[1].start) {
		t.Fatalf("cues overlap: %v", cues)
	}
}
