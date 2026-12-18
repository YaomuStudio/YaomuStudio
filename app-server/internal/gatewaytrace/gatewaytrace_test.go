package gatewaytrace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/logging"
)

func TestAppendWritesCompleteTraceAndMasksSecrets(t *testing.T) {
	dir := t.TempDir()
	log, err := logging.New(logging.Options{Path: filepath.Join(dir, "logs", "core.log"), Fallback: os.Stderr})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	defer log.Close()
	task := Task{TaskID: "task-1", StepID: "04_extract", Attempt: 2, NodeKey: "04_extract", Adapter: "ocr"}
	ctx := WithTask(context.Background(), task)
	body := strings.Repeat("x", 20_000)
	Append(log, ctx, "gateway.request", map[string]any{
		"url":     "http://127.0.0.1:8790/v1/video/erase?model=m",
		"headers": map[string]string{"Authorization": "Bearer secret", "Content-Type": "application/json"},
		"body":    body,
		"nested":  map[string]any{"api_key": "k", "keep": "v"},
	})
	data, err := os.ReadFile(TracePath(log, task))
	if err != nil {
		t.Fatalf("read trace: %v", err)
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &record); err != nil {
		t.Fatalf("unmarshal trace: %v", err)
	}
	if record["task_id"] != "task-1" || record["event"] != "gateway.request" {
		t.Fatalf("record = %+v", record)
	}
	if record["body"] != body {
		t.Fatalf("body was truncated: len=%d want=%d", len(record["body"].(string)), len(body))
	}
	headers := record["headers"].(map[string]any)
	if headers["Authorization"] != "[redacted]" || headers["Content-Type"] != "application/json" {
		t.Fatalf("headers = %+v", headers)
	}
	nested := record["nested"].(map[string]any)
	if nested["api_key"] != "[redacted]" || nested["keep"] != "v" {
		t.Fatalf("nested = %+v", nested)
	}
}

func TestMergeRunnerTraceAddsTaskMetadata(t *testing.T) {
	dir := t.TempDir()
	log, err := logging.New(logging.Options{Path: filepath.Join(dir, "logs", "core.log"), Fallback: os.Stderr})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	defer log.Close()
	src := filepath.Join(dir, "attempt", "gateway-trace.jsonl")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte(`{"event":"gateway.request","body":"full"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := Task{TaskID: "task-2", StepID: "05_erase", Attempt: 1, NodeKey: "05_erase", Adapter: "subtitle_erase"}
	count, rel := MergeRunnerTrace(log, task, src)
	if count != 1 || rel != "gateway/task-2-attempt-1.jsonl" {
		t.Fatalf("count=%d rel=%q", count, rel)
	}
	data, err := os.ReadFile(TracePath(log, task))
	if err != nil {
		t.Fatalf("read dest: %v", err)
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &record); err != nil {
		t.Fatal(err)
	}
	if record["task_id"] != "task-2" || record["node_key"] != "05_erase" || record["adapter"] != "subtitle_erase" || record["body"] != "full" {
		t.Fatalf("record = %+v", record)
	}
}
