package openai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

func ocrBatchAdapter() modeladapter.Adapter {
	return modeladapter.Adapter{
		ID:       "ocr.paddleocr_v6",
		Slot:     "ocr",
		ModelID:  "baidu/PP-OCRv6",
		Endpoint: "ocr",
		Errors: map[string]string{
			"image_required": "INVALID_REQUEST",
			"not_ready":      "CAPABILITY_UNVERIFIED",
		},
	}
}

func TestOCRBatchUsesRequestsShape(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/ocr/batch" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[{"id":"a","status":"ok","ocr":{"images":[{"lines":[{"text":"Hello","score":0.99,"polygon":[[0,0],[10,0],[10,5],[0,5]]}]}]}}]}`)
	}))
	defer server.Close()

	images, err := New(server.URL, "").OCRBatch(context.Background(), ocrBatchAdapter(), []OCRFrame{{ID: "a", Path: "/data/a.png"}})
	if err != nil {
		t.Fatalf("OCRBatch: %v", err)
	}
	if body["model"] != "baidu/PP-OCRv6" {
		t.Fatalf("model = %v", body["model"])
	}
	requests, _ := body["requests"].([]any)
	if len(requests) != 1 {
		t.Fatalf("requests = %v", body["requests"])
	}
	item := requests[0].(map[string]any)
	if item["id"] != "a" || item["image"] != "/data/a.png" {
		t.Fatalf("request item = %v", item)
	}
	if item["include_polygons"] != true {
		t.Fatalf("include_polygons = %v", item["include_polygons"])
	}
	if len(images["a"].Lines) != 1 || images["a"].Lines[0].Text != "Hello" {
		t.Fatalf("images = %+v", images)
	}
}

func TestOCRBatchFallsBackToBase64(t *testing.T) {
	framePath := filepath.Join(t.TempDir(), "frame.png")
	if err := os.WriteFile(framePath, []byte("png-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	var attempts int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		requests := body["requests"].([]any)
		image := requests[0].(map[string]any)["image"].(string)
		attempts++
		w.Header().Set("Content-Type", "application/json")
		if attempts == 1 {
			if !strings.HasSuffix(image, "frame.png") {
				t.Fatalf("first attempt image = %q", image)
			}
			_, _ = io.WriteString(w, `{"results":[{"id":"a","status":"error","error":{"code":"image_not_found","message":"no"}}]}`)
			return
		}
		if !strings.HasPrefix(image, "data:image/png;base64,") {
			t.Fatalf("second attempt image = %q", image)
		}
		_, _ = io.WriteString(w, `{"results":[{"id":"a","status":"ok","ocr":{"images":[{"lines":[{"text":"Hi","score":0.9,"polygon":[[0,0],[1,0],[1,1],[0,1]]}]}]}}]}`)
	}))
	defer server.Close()

	images, err := New(server.URL, "").OCRBatch(context.Background(), ocrBatchAdapter(), []OCRFrame{{ID: "a", Path: framePath}})
	if err != nil {
		t.Fatalf("OCRBatch: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	if len(images["a"].Lines) != 1 || images["a"].Lines[0].Text != "Hi" {
		t.Fatalf("images = %+v", images)
	}
}

func TestOCRBatchUnsupported(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer server.Close()

	_, err := New(server.URL, "").OCRBatch(context.Background(), ocrBatchAdapter(), []OCRFrame{{ID: "a", Path: "/data/a.png"}})
	if !errors.Is(err, errOCRBatchUnsupported) {
		t.Fatalf("error = %v, want errOCRBatchUnsupported", err)
	}
}

func TestOCRBatchMapsItemError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[{"id":"a","status":"error","error":{"code":"image_required","message":"missing"}}]}`)
	}))
	defer server.Close()

	_, err := New(server.URL, "").OCRBatch(context.Background(), ocrBatchAdapter(), []OCRFrame{{ID: "a", Path: "/data/a.png"}})
	var callErr *CallError
	if !errors.As(err, &callErr) {
		t.Fatalf("error = %v, want CallError", err)
	}
	if callErr.Code != domain.ErrorCodeInvalidRequest {
		t.Fatalf("code = %s, want INVALID_REQUEST", callErr.Code)
	}
}

func TestOCRBatchTranslatesWSLPaths(t *testing.T) {
	var image string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		requests := body["requests"].([]any)
		image = requests[0].(map[string]any)["image"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[{"id":"a","status":"ok","ocr":{"images":[{"lines":[]}]}}]}`)
	}))
	defer server.Close()

	if _, err := New(server.URL, "", WithWSLPaths(true)).OCRBatch(context.Background(), ocrBatchAdapter(), []OCRFrame{{ID: "a", Path: `C:\frames\a.png`}}); err != nil {
		t.Fatalf("OCRBatch: %v", err)
	}
	if image != "/mnt/c/frames/a.png" {
		t.Fatalf("image = %q, want WSL path", image)
	}
}
