package openai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/execadapter"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/gatewaytrace"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

// ocrBatchPath 是 PP-OCRv6 的 JSON 批量端点；请求体与单图 /v1/ocr 不同。
const ocrBatchPath = "/v1/ocr/batch"

// OCRFrame 是一帧待识别的图片。ID 用于把批量响应映射回帧。
type OCRFrame struct {
	ID   string
	Path string
}

// errOCRBatchUnsupported 表示服务没有批量端点；调用方应退回逐帧 /v1/ocr。
var errOCRBatchUnsupported = errors.New("ocr batch endpoint unsupported")

// errOCRBatchPathFallback 表示服务无法读取本地图片路径；调用方应改用 base64。
var errOCRBatchPathFallback = errors.New("ocr batch local image path rejected")

// ocrPathFallbackCodes 与随包 ocr_studio 的路径回退码保持一致。
var ocrPathFallbackCodes = map[string]bool{
	"image_not_found":            true,
	"local_image_paths_disabled": true,
	"local_image_outside_root":   true,
}

// ocrRetryableCodes 是网关明确可重试的 OCR 错误码。
var ocrRetryableCodes = map[string]bool{
	"server_busy":         true,
	"internal_error":      true,
	"timeout":             true,
	"not_ready":           true,
	"rate_limit_exceeded": true,
}

// OCRBatch 对多帧执行批量 OCR，返回 frame ID → 图像结果。
// 先按本地路径发送；服务拒绝读取路径时自动改用 base64。批量端点不存在时
// 返回 errOCRBatchUnsupported，由调用方退化为逐帧 OCR。
func (c *Client) OCRBatch(ctx context.Context, adapter modeladapter.Adapter, frames []OCRFrame) (map[string]OCRImage, error) {
	if len(frames) == 0 {
		return map[string]OCRImage{}, nil
	}
	result, err := c.ocrBatchOnce(ctx, adapter, frames, false)
	if err == nil {
		return result, nil
	}
	if errors.Is(err, errOCRBatchPathFallback) {
		return c.ocrBatchOnce(ctx, adapter, frames, true)
	}
	return nil, err
}

// ocrBatchOnce 发送一批帧并解析结果。useBase64 为真时把图片内容写进 data URL。
func (c *Client) ocrBatchOnce(ctx context.Context, adapter modeladapter.Adapter, frames []OCRFrame, useBase64 bool) (map[string]OCRImage, error) {
	requests := make([]map[string]any, 0, len(frames))
	for _, frame := range frames {
		image, err := c.ocrImageSource(frame.Path, useBase64)
		if err != nil {
			return nil, err
		}
		requests = append(requests, map[string]any{
			"id":                 frame.ID,
			"image":              image,
			"format":             "json",
			"include_polygons":   true,
			"include_scores":     true,
			"include_det_scores": true,
		})
	}
	payload := map[string]any{
		"model":             adapter.ModelID,
		"continue_on_error": true,
		"requests":          requests,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("openai: encode ocr batch request: %w", err)
	}

	timeout := 120 * time.Second
	if adapter.Limits.TimeoutMs > 0 {
		timeout = time.Duration(adapter.Limits.TimeoutMs) * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	for {
		reqID := strconv.FormatInt(time.Now().UnixNano(), 10)
		url := c.baseURL + ocrBatchPath
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
			req.Header.Set("X-Flashcli-Token", c.token)
		}
		if c.log != nil {
			headers := map[string]string{"Content-Type": "application/json"}
			if c.token != "" {
				headers["Authorization"] = "Bearer [redacted]"
				headers["X-Flashcli-Token"] = "[redacted]"
			}
			c.emitRequest(ctx, reqID, adapter, http.MethodPost, url, "application/json", Input{}, body, headers)
		}
		start := time.Now()
		resp, err := c.http.Do(req)
		dur := time.Since(start)
		if err != nil {
			if c.log != nil {
				fields := map[string]any{
					"request_id": reqID, "endpoint": "ocr_batch", "model": adapter.ModelID,
					"url": url, "duration_ms": dur.Milliseconds(), "error": truncateLog(err.Error()),
				}
				if traceFile := c.traceFile(ctx); traceFile != "" {
					fields["trace_file"] = traceFile
				}
				c.log.Warn("flashcli", "flashcli.error", fields)
				gatewaytrace.Append(c.log, ctx, "gateway.error", map[string]any{
					"request_id": reqID, "endpoint": "ocr_batch", "model": adapter.ModelID,
					"url": url, "duration_ms": dur.Milliseconds(), "error": err.Error(),
				})
			}
			return nil, &CallError{
				Code: domain.ErrorCodeCapabilityUnverified, MessageKey: "error.capability_unverified",
				Message: err.Error(), Retryable: true,
			}
		}
		raw, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("openai: read ocr batch response: %w", readErr)
		}
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
			c.emitResponse(ctx, reqID, adapter, resp.StatusCode, resp.Header, raw, true, dur)
			resp.Body.Close()
			return nil, errOCRBatchUnsupported
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			c.emitResponse(ctx, reqID, adapter, resp.StatusCode, resp.Header, raw, true, dur)
			callErr := mapError(adapter, resp)
			resp.Body.Close()
			if callErr.transient && callErr.RetryAfter > 0 && time.Now().Add(callErr.RetryAfter).Before(deadline) {
				select {
				case <-time.After(callErr.RetryAfter):
					continue
				case <-ctx.Done():
					return nil, callErr
				}
			}
			return nil, callErr
		}
		c.emitResponse(ctx, reqID, adapter, resp.StatusCode, resp.Header, raw, false, dur)

		return parseOCRBatchResponse(adapter, frames, raw, useBase64)
	}
}

func (c *Client) ocrImageSource(path string, useBase64 bool) (string, error) {
	if useBase64 {
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("openai: read ocr frame: %w", err)
		}
		mime := "image/png"
		switch strings.ToLower(filepath.Ext(path)) {
		case ".jpg", ".jpeg":
			mime = "image/jpeg"
		case ".webp":
			mime = "image/webp"
		}
		return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(raw), nil
	}
	if c.wslPaths && execadapter.IsWindowsAbsPath(path) {
		return execadapter.WindowsToWSL(path), nil
	}
	return path, nil
}

// parseOCRBatchResponse 解析 {"results":[...]}；每项成功时读取 ocr.images[0]。
//
// 请求固定携带 continue_on_error=true：单帧失败不能拖垮整批 OCR。丢掉失败帧后
// 仍用其余帧生成字幕/位置；只有整批都失败时才把首个安全错误返回给调用方。
// 路径不可读的专用错误码仍触发整批 base64 回退，避免把可恢复的传输问题当成
// 单帧识别失败。
func parseOCRBatchResponse(adapter modeladapter.Adapter, frames []OCRFrame, raw []byte, useBase64 bool) (map[string]OCRImage, error) {
	var doc struct {
		Results []map[string]any `json:"results"`
		// failed 是服务端声明的失败帧数；结果里可能直接省略这些帧。
		Failed int `json:"failed"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("openai: decode ocr batch response: %w", err)
	}
	if doc.Results == nil {
		return nil, fmt.Errorf("openai: ocr batch response missing results")
	}
	byID := make(map[string]OCRFrame, len(frames))
	for _, frame := range frames {
		byID[frame.ID] = frame
	}
	result := make(map[string]OCRImage, len(frames))
	failed := make(map[string]struct{})
	var firstErr error
	for index, item := range doc.Results {
		frame, ok := byID[ocrItemID(item)]
		if !ok && index < len(frames) {
			// 宽松兼容不返回 id 的服务：按请求顺序对应。
			frame = frames[index]
			ok = true
		}
		if !ok {
			continue
		}
		status, _ := item["status"].(string)
		if status == "ok" || status == "" {
			image, ok := ocrBatchImage(item)
			if !ok {
				return nil, fmt.Errorf("openai: ocr batch result for %s has no images", frame.ID)
			}
			result[frame.ID] = image
			continue
		}
		code, message := ocrItemError(item)
		if !useBase64 && ocrPathFallbackCodes[code] {
			return nil, errOCRBatchPathFallback
		}
		failed[frame.ID] = struct{}{}
		if firstErr == nil {
			mapped := ocrMappedCode(adapter, code)
			firstErr = &CallError{
				Code:       mapped,
				MessageKey: "error." + strings.ToLower(string(mapped)),
				Message:    message,
				Retryable:  ocrRetryableCodes[code],
			}
		}
	}
	if len(result) == 0 && firstErr != nil {
		return nil, firstErr
	}
	// 服务端声明了 failed 时允许对应数量的帧被直接省略；未声明却缺帧仍按
	// 协议错误处理，避免把截断/错序响应当成“本帧无文字”。
	missing := 0
	var firstMissing string
	for _, frame := range frames {
		if _, ok := result[frame.ID]; ok {
			continue
		}
		if _, ok := failed[frame.ID]; ok {
			continue
		}
		missing++
		if firstMissing == "" {
			firstMissing = frame.ID
		}
	}
	if missing > doc.Failed {
		return nil, fmt.Errorf("openai: ocr batch response missing frame %s", firstMissing)
	}
	return result, nil
}

func ocrItemID(item map[string]any) string {
	if id, ok := item["id"].(string); ok {
		return id
	}
	return ""
}

func ocrBatchImage(item map[string]any) (OCRImage, bool) {
	block, _ := item["ocr"].(map[string]any)
	if block == nil {
		if result, ok := item["result"].(map[string]any); ok {
			block, _ = result["ocr"].(map[string]any)
			if block == nil {
				block = result
			}
		}
	}
	if block == nil {
		return OCRImage{}, false
	}
	parsed := parseOCRResult(block)
	if len(parsed.Images) == 0 {
		// 空帧可能返回空 images；视为“本帧无文字”而不是协议错误。
		return OCRImage{}, true
	}
	return parsed.Images[0], true
}

func ocrItemError(item map[string]any) (code, message string) {
	raw, _ := item["error"].(map[string]any)
	if raw == nil {
		return "", "OCR frame failed"
	}
	code, _ = raw["code"].(string)
	message, _ = raw["message"].(string)
	if message == "" {
		message = "OCR frame failed"
	}
	return code, message
}

func ocrMappedCode(adapter modeladapter.Adapter, code string) domain.ErrorCode {
	if mapped, ok := adapter.Errors[code]; ok {
		return domain.ErrorCode(mapped)
	}
	return domain.ErrorCodeCapabilityUnverified
}
