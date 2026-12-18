// Package gatewaytrace 记录每个任务 attempt 与 flashserver 网关的完整交互 JSONL。
//
// core.log 的字段会截断到 512 字节且只保留安全摘要；排查失败时需要完整参数、
// 上传文件信息、响应体、作业状态与耗时，因此单独落到
// {logs}/gateway/<task_id>-attempt-<n>.jsonl，一行一次交互。
// 凭据（Authorization/Token/PASSWORD 等）不写入；其余业务参数与响应原文保留。
package gatewaytrace

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/logging"
)

// Task 是网关 trace 的任务上下文。
type Task struct {
	TaskID  string
	StepID  string
	Attempt int
	NodeKey string
	Adapter string
}

type contextKey struct{}

// WithTask 把任务元数据放进 context，供网关客户端写入对应任务的 trace 文件。
func WithTask(ctx context.Context, task Task) context.Context {
	return context.WithValue(ctx, contextKey{}, task)
}

// TaskFromContext 读取 context 中的任务元数据。
func TaskFromContext(ctx context.Context) (Task, bool) {
	if ctx == nil {
		return Task{}, false
	}
	task, ok := ctx.Value(contextKey{}).(Task)
	return task, ok && task.TaskID != ""
}

// TracePath 返回任务 attempt 的完整网关 trace 文件路径；日志器不可用时返回空。
func TracePath(log *logging.Logger, task Task) string {
	if log == nil || strings.TrimSpace(task.TaskID) == "" {
		return ""
	}
	logsDir := filepath.Dir(log.Path())
	return filepath.Join(logsDir, "gateway", fmt.Sprintf("%s-attempt-%d.jsonl", task.TaskID, task.Attempt))
}

// RelativePath 返回相对日志目录的 trace 路径（写入 core.log 用，避免绝对路径）。
func RelativePath(log *logging.Logger, task Task) string {
	if log == nil || strings.TrimSpace(task.TaskID) == "" {
		return ""
	}
	return filepath.ToSlash(filepath.Join("gateway", fmt.Sprintf("%s-attempt-%d.jsonl", task.TaskID, task.Attempt)))
}

var (
	mu          sync.Mutex
	sensitiveRe = regexp.MustCompile(`(?i)(authorization|x-flashcli-token|api[_-]?key|token|secret|password|passwd|cookie|credential|private[_-]?key|bearer)`)
)

// sanitizeSecrets 递归遮蔽明显凭据键，正文和业务参数保持完整。
func sanitizeSecrets(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			if sensitiveRe.MatchString(key) {
				out[key] = "[redacted]"
				continue
			}
			out[key] = sanitizeSecrets(item)
		}
		return out
	case map[string]string:
		out := make(map[string]any, len(v))
		for key, item := range v {
			if sensitiveRe.MatchString(key) {
				out[key] = "[redacted]"
				continue
			}
			out[key] = item
		}
		return out
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			out = append(out, sanitizeSecrets(item))
		}
		return out
	default:
		return value
	}
}

// Append 在当前 ctx 对应的任务 trace 文件追加一条记录；无任务上下文时忽略。
func Append(log *logging.Logger, ctx context.Context, event string, fields map[string]any) {
	task, ok := TaskFromContext(ctx)
	if !ok {
		return
	}
	AppendToFile(TracePath(log, task), task, event, fields)
}

// AppendToFile 把一条记录追加到指定 trace 文件。fields 中的凭据键会被遮蔽。
func AppendToFile(path string, task Task, event string, fields map[string]any) {
	if strings.TrimSpace(path) == "" {
		return
	}
	record := map[string]any{
		"ts":      time.Now().UTC().Format(time.RFC3339Nano),
		"task_id": task.TaskID,
		"attempt": task.Attempt,
		"event":   event,
	}
	if task.StepID != "" {
		record["step_id"] = task.StepID
	}
	if task.NodeKey != "" {
		record["node_key"] = task.NodeKey
	}
	if task.Adapter != "" {
		record["adapter"] = task.Adapter
	}
	for key, value := range fields {
		record[key] = sanitizeSecrets(value)
	}
	line, err := json.Marshal(record)
	if err != nil {
		return
	}
	line = append(line, '\n')
	mu.Lock()
	defer mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = file.Write(line)
	_ = file.Close()
}

// MergeRunnerTrace 把 Runner 写在 output_dir 下的 gateway-trace.jsonl 合并进日志目录，
// 补充 task_id/attempt/node_key/adapter 元数据，返回记录数与相对日志目录的路径。
func MergeRunnerTrace(log *logging.Logger, task Task, sourcePath string) (int, string) {
	if strings.TrimSpace(sourcePath) == "" {
		return 0, ""
	}
	file, err := os.Open(sourcePath)
	if err != nil {
		return 0, ""
	}
	defer file.Close()
	destPath := TracePath(log, task)
	if destPath == "" {
		return 0, ""
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return 0, ""
	}
	dest, err := os.OpenFile(destPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, ""
	}
	defer dest.Close()

	count := 0
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		record := map[string]any{}
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			record = map[string]any{"event": "runner.raw", "line": raw}
		}
		if _, ok := record["task_id"]; !ok {
			record["task_id"] = task.TaskID
		}
		if _, ok := record["attempt"]; !ok {
			record["attempt"] = task.Attempt
		}
		if task.StepID != "" {
			if _, ok := record["step_id"]; !ok {
				record["step_id"] = task.StepID
			}
		}
		if task.NodeKey != "" {
			if _, ok := record["node_key"]; !ok {
				record["node_key"] = task.NodeKey
			}
		}
		if task.Adapter != "" {
			if _, ok := record["adapter"]; !ok {
				record["adapter"] = task.Adapter
			}
		}
		line, err := json.Marshal(sanitizeSecrets(record))
		if err != nil {
			continue
		}
		line = append(line, '\n')
		if _, err := dest.Write(line); err == nil {
			count++
		}
	}
	return count, RelativePath(log, task)
}
