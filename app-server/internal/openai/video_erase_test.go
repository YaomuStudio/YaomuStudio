package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

func videoEraseAdapter() modeladapter.Adapter {
	return modeladapter.Adapter{
		ID:       "subtitle_erase.minimax_remover",
		Slot:     "subtitle-erase",
		ModelID:  "minimax_remover",
		Endpoint: "video_erase",
		Request: modeladapter.RequestRule{
			Video:      "{{video.source}}",
			Mask:       "{{mask.source}}",
			Parameters: map[string]any{"output": map[string]any{"format": "mp4"}},
		},
		Response: modeladapter.ResponseRule{Type: "json", Fields: map[string]string{"status": "status", "job_id": "job_id", "output": "output"}},
	}
}

func TestVideoErase(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/video/erase" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		if r.URL.Query().Get("model") != "minimax_remover" {
			t.Fatalf("query model = %q", r.URL.Query().Get("model"))
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"video.erase.result","status":"completed","job_id":"erase-1","output":{"format":"mp4","mp4_url":"/v1/video/erase/files/erase-1/output.mp4"}}`)
	}))
	defer server.Close()

	result, err := New(server.URL, "").VideoErase(context.Background(), videoEraseAdapter(), "/data/clip.mp4", "/data/mask.png")
	if err != nil {
		t.Fatalf("VideoErase: %v", err)
	}
	if result.Status != "completed" || result.Output.MP4URL != "/v1/video/erase/files/erase-1/output.mp4" {
		t.Fatalf("result = %+v", result)
	}
	if body["video"] != "/data/clip.mp4" || body["mask"] != "/data/mask.png" {
		t.Fatalf("body = %v", body)
	}
	if _, hasModel := body["model"]; hasModel {
		t.Fatalf("custom body must not contain model: %v", body)
	}
	if out, _ := body["output"].(map[string]any); out["format"] != "mp4" {
		t.Fatalf("output = %v", body["output"])
	}
}

func TestDownloadFile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/video/erase/files/erase-1/output.mp4" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		if r.URL.Query().Get("model") != "minimax_remover" {
			t.Fatalf("query model = %q", r.URL.Query().Get("model"))
		}
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write([]byte("fake-mp4"))
	}))
	defer server.Close()

	data, err := New(server.URL, "").DownloadFile(context.Background(), videoEraseAdapter(), "/v1/video/erase/files/erase-1/output.mp4")
	if err != nil {
		t.Fatalf("DownloadFile: %v", err)
	}
	if string(data) != "fake-mp4" {
		t.Fatalf("data = %q", data)
	}
}
