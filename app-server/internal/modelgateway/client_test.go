package modelgateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"xym/Qwen3-ASR-1.7B-with-Qwen3-ForcedAligner-0.6B:1.0.3": "qwen3-asr-1.7b-with-qwen3-forcedaligner-0.6b",
		"Qwen/Qwen3-ASR-1.7B-with-Qwen3-ForcedAligner-0.6B":      "qwen3-asr-1.7b-with-qwen3-forcedaligner-0.6b",
		"k2-fsa/OmniVoice":             "omnivoice",
		"xym/OmniVoice:1.0.1":          "omnivoice",
		"  Tencent-Hunyuan/Hy-MT2-7B ": "hy-mt2-7b",
	}
	for in, want := range cases {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q)=%q want %q", in, got, want)
		}
	}
}

func TestClientListPreloadUnload(t *testing.T) {
	var gotAuth, gotToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotToken = r.Header.Get("X-Flashcli-Token")
		switch r.URL.Path {
		case "/api/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				// 真实 loaded 是 resident 实例对象数组；确保对象形态也能解析。
				"loaded": []map[string]any{{"ref": "x", "state": "ready"}},
				"models": []map[string]any{{
					"ref": "xym/Qwen3-ASR-1.0:1.0.3", "preload": "preloaded",
					"resident": "ready", "active_requests": 2,
				}},
			})
		case "/api/v1/models/preload":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"job_id": "preload-1", "preload": "preloading",
				"ref":             "xym/Qwen3-ASR-1.0:1.0.3",
				"requested_model": body["ref"], "state": "running",
			})
		case "/api/v1/models/unload":
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	c := New(srv.URL, "tok")
	list, err := c.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Models) != 1 || list.Models[0].Resident != "ready" || list.Models[0].ActiveRequests != 2 {
		t.Fatalf("unexpected list: %+v", list)
	}
	if gotAuth != "Bearer tok" || gotToken != "tok" {
		t.Fatalf("auth headers: %q / %q", gotAuth, gotToken)
	}
	pre, err := c.Preload(context.Background(), "Qwen/Qwen3-ASR-1.0")
	if err != nil {
		t.Fatal(err)
	}
	if pre.RequestedModel != "Qwen/Qwen3-ASR-1.0" || pre.Ref == "" {
		t.Fatalf("unexpected preload: %+v", pre)
	}
	if err := c.Unload(context.Background(), pre.Ref, true); err != nil {
		t.Fatal(err)
	}
}

func TestClientJob(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/jobs/preload-59" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "preload-59", "type": "preload", "state": "failed",
			"error": "ELF inspector installation failed: apt-get update failed: exit status 100",
		})
	}))
	defer srv.Close()
	job, err := New(srv.URL, "").Job(context.Background(), "preload-59")
	if err != nil {
		t.Fatal(err)
	}
	if job.State != "failed" || !strings.Contains(job.Error, "apt-get update failed") {
		t.Fatalf("unexpected job: %+v", job)
	}
}

func TestClientError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "model not found", http.StatusNotFound)
	}))
	defer srv.Close()
	_, err := New(srv.URL, "").List(context.Background())
	if err == nil || !strings.Contains(err.Error(), "status 404") {
		t.Fatalf("expected 404 error, got %v", err)
	}
}
