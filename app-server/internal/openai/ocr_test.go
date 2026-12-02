package openai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

func ocrAdapter() modeladapter.Adapter {
	return modeladapter.Adapter{
		ID:       "ocr.paddleocr_v6",
		Slot:     "ocr",
		ModelID:  "aodianyun/paddleocr_v6:1.0.3",
		Endpoint: "ocr",
		Request: modeladapter.RequestRule{
			Images: []string{"{{image.path}}"},
		},
		Response: modeladapter.ResponseRule{Type: "json", Fields: map[string]string{"text": "text", "images": "images"}},
	}
}

func TestOCR(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/ocr" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		if r.URL.Query().Get("model") != "aodianyun/paddleocr_v6:1.0.3" {
			t.Fatalf("query model = %q", r.URL.Query().Get("model"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"ocr.result","text":"Hello\nWorld","images":[{"index":0,"text":"Hello\nWorld","lines":[{"text":"Hello","score":0.99,"polygon":[[0,0],[10,0],[10,5],[0,5]]},{"text":"World","score":0.98,"polygon":[[0,10],[10,10],[10,15],[0,15]]}]}]}`)
	}))
	defer server.Close()

	result, err := New(server.URL, "").OCR(context.Background(), ocrAdapter(), "/data/frame.png")
	if err != nil {
		t.Fatalf("OCR: %v", err)
	}
	if result.Text != "Hello\nWorld" {
		t.Fatalf("text = %q", result.Text)
	}
	if len(result.Images) != 1 || len(result.Images[0].Lines) != 2 {
		t.Fatalf("images = %+v", result.Images)
	}
	if result.Images[0].Lines[0].Text != "Hello" || result.Images[0].Lines[0].Score != 0.99 {
		t.Fatalf("line[0] = %+v", result.Images[0].Lines[0])
	}
	if len(result.Images[0].Lines[0].Polygon) != 4 {
		t.Fatalf("polygon = %+v", result.Images[0].Lines[0].Polygon)
	}
}
