package openai

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/gatewaytrace"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

// VideoEraseOutput 是 /v1/video/erase 同步响应的产物描述。
type VideoEraseOutput struct {
	Format string
	MP4URL string
	ZipURL string
}

// VideoEraseResult 是 /v1/video/erase 的解析结果。
type VideoEraseResult struct {
	Status string
	JobID  string
	Output VideoEraseOutput
}

// VideoErase 同步调用视频擦除（掩码引导修复），返回产物描述。
//
// 这是帧级擦除管线的传输原语：视频源/掩码源用本地路径，产物经
// mp4_url/zip_url 再下载（见 DownloadFile）。异步/任务轮询属后续接线。
func (c *Client) VideoErase(ctx context.Context, adapter modeladapter.Adapter, videoSource, maskSource string) (VideoEraseResult, error) {
	result, err := c.Invoke(ctx, adapter, Input{Values: map[string]string{
		"video.source": videoSource,
		"mask.source":  maskSource,
	}})
	if err != nil {
		return VideoEraseResult{}, err
	}
	return parseVideoErase(result.Object)
}

func parseVideoErase(object map[string]any) (VideoEraseResult, error) {
	var out VideoEraseResult
	out.Status, _ = object["status"].(string)
	out.JobID, _ = object["job_id"].(string)
	if raw, ok := object["output"].(map[string]any); ok {
		out.Output.Format, _ = raw["format"].(string)
		out.Output.MP4URL, _ = raw["mp4_url"].(string)
		out.Output.ZipURL, _ = raw["zip_url"].(string)
	}
	if out.Status != "completed" {
		return VideoEraseResult{}, fmt.Errorf("openai: video erase status %q", out.Status)
	}
	if out.Output.MP4URL == "" && out.Output.ZipURL == "" {
		return VideoEraseResult{}, fmt.Errorf("openai: video erase produced no output url")
	}
	return out, nil
}

// DownloadFile 从网关下载一个产物（如 /v1/video/erase/files/<job>/output.mp4）。
//
// path 是响应的相对产物路径；自定义路径下载需带 ?model= 选择器（网关契约 §6.4）。
func (c *Client) DownloadFile(ctx context.Context, adapter modeladapter.Adapter, path string) ([]byte, error) {
	if !strings.Contains(path, "?") {
		q := url.Values{}
		q.Set("model", adapter.ModelID)
		path = path + "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	headers := map[string]string{}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
		headers["Authorization"] = "Bearer [redacted]"
	}
	if c.log != nil && c.traceFile(ctx) != "" {
		c.log.Info("flashcli", "flashcli.request", map[string]any{
			"endpoint": adapter.Endpoint, "model": adapter.ModelID, "method": http.MethodGet,
			"url": c.baseURL + path, "trace_file": c.traceFile(ctx),
		})
		gatewaytrace.Append(c.log, ctx, "gateway.request", map[string]any{
			"endpoint": adapter.Endpoint, "model": adapter.ModelID, "method": http.MethodGet,
			"url": c.baseURL + path, "headers": headers,
		})
	}
	start := time.Now()
	resp, err := c.http.Do(req)
	dur := time.Since(start)
	if err != nil {
		if c.log != nil {
			c.log.Warn("flashcli", "flashcli.error", map[string]any{
				"endpoint": adapter.Endpoint, "model": adapter.ModelID, "method": http.MethodGet,
				"url": c.baseURL + path, "duration_ms": dur.Milliseconds(), "error": truncateLog(err.Error()),
			})
			gatewaytrace.Append(c.log, ctx, "gateway.error", map[string]any{
				"endpoint": adapter.Endpoint, "model": adapter.ModelID, "method": http.MethodGet,
				"url": c.baseURL + path, "duration_ms": dur.Milliseconds(), "error": err.Error(),
			})
		}
		return nil, &CallError{Code: domain.ErrorCodeCapabilityUnverified, MessageKey: "error.capability_unverified", Retryable: true}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(resp.Body)
		if c.log != nil {
			fields := map[string]any{
				"endpoint": adapter.Endpoint, "model": adapter.ModelID, "method": http.MethodGet,
				"url": c.baseURL + path, "status": resp.StatusCode, "duration_ms": dur.Milliseconds(),
				"bytes": len(raw), "body": truncateLog(string(raw)),
			}
			if traceFile := c.traceFile(ctx); traceFile != "" {
				fields["trace_file"] = traceFile
			}
			c.log.Warn("flashcli", "flashcli.error", fields)
			gatewaytrace.Append(c.log, ctx, "gateway.response", map[string]any{
				"endpoint": adapter.Endpoint, "model": adapter.ModelID, "method": http.MethodGet,
				"url": c.baseURL + path, "status": resp.StatusCode, "headers": headerMap(resp.Header),
				"bytes": len(raw), "duration_ms": dur.Milliseconds(), "body": string(raw),
			})
		}
		return nil, mapError(adapter, resp)
	}
	raw, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, readErr
	}
	if c.log != nil {
		c.log.Info("flashcli", "flashcli.response", map[string]any{
			"endpoint": adapter.Endpoint, "model": adapter.ModelID, "method": http.MethodGet,
			"url": c.baseURL + path, "status": resp.StatusCode, "bytes": len(raw),
			"duration_ms": dur.Milliseconds(), "trace_file": c.traceFile(ctx),
		})
		gatewaytrace.Append(c.log, ctx, "gateway.response", map[string]any{
			"endpoint": adapter.Endpoint, "model": adapter.ModelID, "method": http.MethodGet,
			"url": c.baseURL + path, "status": resp.StatusCode, "headers": headerMap(resp.Header),
			"bytes": len(raw), "duration_ms": dur.Milliseconds(),
		})
	}
	return raw, nil
}
