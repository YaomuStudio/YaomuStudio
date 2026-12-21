// Package openai 实现 YaomuStudio 到 FlashCLI OpenAI 网关的 HTTP 传输层。
//
// 依据 contracts/flashcli-openai-gateway.md 与 contracts/model-adapter-rules.md：
// 传输层只负责按 modeladapter.Adapter 规则构造 OpenAI/自定义路径请求、发送、
// 解析响应、映射错误；业务规则（prompt、参数、槽位）仍由规则数据描述，不在本包内。
package openai

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/execadapter"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/gatewaytrace"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/logging"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

// DefaultBaseURL 是 FlashCLI flashserver 网关的默认回环地址（见网关契约 §2）。
const DefaultBaseURL = "http://127.0.0.1:8790"

// endpointSpec 描述一个端点如何映射到 HTTP 请求。
type endpointSpec struct {
	path   string
	method string
	// modelInQuery 为真时模型选择器放在 `?model=` 查询（自定义路径，正文不含 model）。
	modelInQuery bool
	// multipart 为真时使用 multipart/form-data，否则 application/json。
	multipart bool
}

var endpointSpecs = map[string]endpointSpec{
	"chat":                {path: "/v1/chat/completions", method: http.MethodPost},
	"audio_transcription": {path: "/v1/audio/transcriptions", method: http.MethodPost, multipart: true},
	"audio_translation":   {path: "/v1/audio/translations", method: http.MethodPost, multipart: true},
	"audio_speech":        {path: "/v1/audio/speech", method: http.MethodPost},
	"ocr":                 {path: "/v1/ocr", method: http.MethodPost, modelInQuery: true},
	"ocr_batch":           {path: "/v1/ocr/batch", method: http.MethodPost, modelInQuery: true},
	"video_erase":         {path: "/v1/video/erase", method: http.MethodPost, modelInQuery: true},
	"audio_separations":   {path: "/v1/audio/separations", method: http.MethodPost, modelInQuery: true},
}

// Client 是 OpenAI 网关的 HTTP 客户端。
type Client struct {
	baseURL    string
	token      string
	promptRoot string
	http       *http.Client
	// wslPaths 为真时，出站盘符路径翻译为 /mnt/<drive>、入站 /mnt/<drive> 转回盘符路径。
	// 适用于应用在 Windows、flashserver 跑在 WSL 的场景；flashserver 原生同宿主时保持关闭。
	wslPaths bool
	// log 可选：用于把「请求参数 / 回传内容」写进本地诊断日志，便于分析问题。
	log *logging.Logger
}

// Option 配置 Client。
type Option func(*Client)

// WithPromptRoot 设置 system_prompt_file 相对路径的解析根目录。
func WithPromptRoot(root string) Option {
	return func(c *Client) { c.promptRoot = root }
}

// WithLogger 注入诊断日志器：每次调用会记录请求参数与响应体（截断、脱敏）。
func WithLogger(l *logging.Logger) Option {
	return func(c *Client) { c.log = l }
}

// WithWSLPaths 启用 WSL 路径模式：应用在 Windows、flashserver 在 WSL 时，
// 出站把盘符绝对路径（C:\x 或 C:/x）翻译成 /mnt/c/x，入站把 /mnt/c/x 转回 C:\x。
// 对所有槽位统一生效；multipart 上传字段（本地打开）不翻译。
func WithWSLPaths(enabled bool) Option {
	return func(c *Client) { c.wslPaths = enabled }
}

// maxLogBody 限制单条请求/响应体日志的字符数，避免超长文本撑爆日志。
const maxLogBody = 64 * 1024

func truncateLog(text string) string {
	text = logging.RedactText(text)
	if len(text) <= maxLogBody {
		return text
	}
	return text[:maxLogBody] + fmt.Sprintf(" …(+%d bytes)", len(text)-maxLogBody)
}

// isBinaryContentType 报告是否为二进制载荷（音频/视频/图片/流），这类只记字节数。
func isBinaryContentType(ct string) bool {
	ct = strings.ToLower(ct)
	for _, p := range []string{"audio/", "video/", "image/", "application/octet-stream"} {
		if strings.Contains(ct, p) {
			return true
		}
	}
	return false
}

// emitRequest 记录一次实际发送的 flashserver 接口调用：core.log 写安全摘要，
// 同时把完整请求信息（URL、头、表单/文件元数据、完整 params/body）写入该任务的
// gateway trace JSONL，供失败排查。
func (c *Client) emitRequest(ctx context.Context, reqID string, adapter modeladapter.Adapter, method, fullURL, contentType string, in Input, payload []byte, headers map[string]string) {
	if c.log == nil {
		return
	}
	fields := map[string]any{
		"request_id":   reqID,
		"endpoint":     adapter.Endpoint,
		"model":        adapter.ModelID,
		"method":       method,
		"url":          fullURL,
		"content_type": contentType,
	}
	if traceFile := c.traceFile(ctx); traceFile != "" {
		fields["trace_file"] = traceFile
	}
	trace := map[string]any{
		"request_id":   reqID,
		"endpoint":     adapter.Endpoint,
		"model":        adapter.ModelID,
		"method":       method,
		"url":          fullURL,
		"content_type": contentType,
		"headers":      headers,
		"body_bytes":   len(payload),
	}
	if strings.Contains(contentType, "multipart") {
		fields["body_bytes"] = len(payload)
		// multipart 正文是二进制，额外把可读表单字段（model/language/参数）单独记出来，
		// 否则 ASR 等上传类调用在日志里只剩字节数，看不到“传参”。
		form := map[string]any{"model": adapter.ModelID}
		if adapter.Request.Audio != nil && adapter.Request.Audio.Language != "" {
			form["language"] = expand(adapter.Request.Audio.Language, in.Values)
		}
		for k, v := range adapter.Request.Parameters {
			if s, ok := v.(string); ok {
				form[k] = expand(s, in.Values)
			} else {
				form[k] = v
			}
		}
		fields["form"] = form
		trace["form"] = form
		trace["parameters"] = adapter.Request.Parameters
	} else if isBinaryContentType(contentType) {
		fields["body_bytes"] = len(payload)
		sum := sha256.Sum256(payload)
		trace["body_sha256"] = hex.EncodeToString(sum[:])
	} else if len(payload) > 0 {
		fields["body"] = truncateLog(string(payload))
		trace["body"] = string(payload)
	}
	if len(in.Values) > 0 {
		values := in.Values
		if c.wslPaths {
			values = translateFlashserverPaths(in.Values)
		}
		if raw, err := json.Marshal(values); err == nil {
			fields["params"] = truncateLog(string(raw))
		}
		trace["params"] = values
	}
	if len(in.Files) > 0 {
		files := map[string]any{}
		traceFiles := map[string]any{}
		for name, p := range in.Files {
			var size int64 = -1
			if st, err := os.Stat(p); err == nil {
				size = st.Size()
			}
			files[name] = size
			traceFiles[name] = map[string]any{"path": p, "bytes": size}
		}
		fields["files"] = files
		trace["files"] = traceFiles
	}
	c.log.Info("flashcli", "flashcli.request", fields)
	gatewaytrace.Append(c.log, ctx, "gateway.request", trace)
}

// traceFile 返回当前任务上下文对应的 gateway trace 相对路径。
func (c *Client) traceFile(ctx context.Context) string {
	task, ok := gatewaytrace.TaskFromContext(ctx)
	if !ok {
		return ""
	}
	return gatewaytrace.RelativePath(c.log, task)
}

// emitResponse 记录 flashserver 的回传：core.log 写安全摘要，gateway trace 写完整响应。
func (c *Client) emitResponse(ctx context.Context, reqID string, adapter modeladapter.Adapter, status int, header http.Header, body []byte, isErr bool, dur time.Duration) {
	if c.log == nil {
		return
	}
	contentType := ""
	if header != nil {
		contentType = header.Get("Content-Type")
	}
	fields := map[string]any{
		"request_id":   reqID,
		"endpoint":     adapter.Endpoint,
		"model":        adapter.ModelID,
		"status":       status,
		"content_type": contentType,
		"bytes":        len(body),
		"duration_ms":  dur.Milliseconds(),
	}
	if traceFile := c.traceFile(ctx); traceFile != "" {
		fields["trace_file"] = traceFile
	}
	textLike := strings.Contains(contentType, "json") || strings.Contains(contentType, "text") ||
		len(bytes.TrimSpace(body)) > 0 && (bytes.TrimSpace(body)[0] == '{' || bytes.TrimSpace(body)[0] == '[')
	if textLike {
		fields["body"] = truncateLog(string(body))
	}
	// 错误返回即便不是 json/text（如代理返回的 HTML 502），也记下可读正文，方便定位。
	if isErr && fields["body"] == nil && len(body) > 0 && !bytes.Contains(body, []byte{0}) {
		fields["body"] = truncateLog(string(body))
	}
	trace := map[string]any{
		"request_id":  reqID,
		"endpoint":    adapter.Endpoint,
		"model":       adapter.ModelID,
		"status":      status,
		"headers":     headerMap(header),
		"bytes":       len(body),
		"duration_ms": dur.Milliseconds(),
	}
	if textLike || isErr && len(body) > 0 && !bytes.Contains(body, []byte{0}) {
		trace["body"] = string(body)
	} else if len(body) > 0 {
		sum := sha256.Sum256(body)
		trace["body_sha256"] = hex.EncodeToString(sum[:])
	}
	if isErr {
		c.log.Warn("flashcli", "flashcli.error", fields)
	} else {
		c.log.Info("flashcli", "flashcli.response", fields)
	}
	gatewaytrace.Append(c.log, ctx, "gateway.response", trace)
}

// headerMap 把 HTTP 头转成可 JSON 序列化的 map；凭据类头由 gatewaytrace 统一遮蔽。
func headerMap(header http.Header) map[string]any {
	if len(header) == 0 {
		return nil
	}
	out := make(map[string]any, len(header))
	for key, values := range header {
		if len(values) == 1 {
			out[key] = values[0]
		} else {
			out[key] = values
		}
	}
	return out
}

// New 构造客户端；baseURL 为空时使用默认回环地址。
func New(baseURL, token string, opts ...Option) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	c := &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		http:    &http.Client{},
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Input 是一次调用的已解析输入。
type Input struct {
	// Values 是占位符 `{{key}}` 的取值（如 segment.text、image.path、language）。
	Values map[string]string
	// Files 是 multipart 上传字段到本地文件路径的映射（如 file / video / mask）。
	Files map[string]string
}

// CallResult 是解析后的响应。
type CallResult struct {
	// Text 是 response.type == "text" 时提取的文本。
	Text string
	// Object 是 response.type == "json" 时按 fields 提取的对象（无 fields 时为整体）。
	Object map[string]any
	// Audio 是 response.type == "audio" 时返回的原始字节。
	Audio []byte
	// MediaType 是音频响应的 Content-Type。
	MediaType string
}

// CallError 是把 FlashCLI/OpenAI 错误映射到安全码后的错误。
type CallError struct {
	Code       domain.ErrorCode
	MessageKey string
	// Message 是网关返回的原始 message/detail（仅用于本地日志，不对外）。
	Message    string
	Retryable  bool
	RetryAfter time.Duration
	ActionIDs  []domain.ID
	// transient 表示 flashserver 侧临时不可用（模型启动/服务错误），可退避重试。
	transient bool
}

func (e *CallError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("%s: %s (%s)", e.Code, e.MessageKey, e.Message)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.MessageKey)
}

// defaultRetryAfter 是缺失 Retry-After 时的兜底等待（flashserver 契约整数秒，不会为 0）。
const defaultRetryAfter = 5 * time.Second

// maxTransientAttempts 限制模型启动/服务错误的重试次数，避免永久故障把
// 适配器超时全部耗在重试上；首次请求也算一次。
const maxTransientAttempts = 4

// Invoke 按 adapter.Endpoint 分发并执行一次模型调用；对 503 model_preparing /
// model_starting（自动拉取/启动）按 Retry-After 重试，直到 adapter 超时或 ctx 取消。
func (c *Client) Invoke(ctx context.Context, adapter modeladapter.Adapter, in Input) (CallResult, error) {
	spec, ok := endpointSpecs[adapter.Endpoint]
	if !ok {
		return CallResult{}, fmt.Errorf("openai: unsupported endpoint %q", adapter.Endpoint)
	}
	path := spec.path
	if spec.modelInQuery {
		q := url.Values{}
		q.Set("model", adapter.ModelID)
		path = path + "?" + q.Encode()
	}

	var deadline time.Time
	if adapter.Limits.TimeoutMs > 0 {
		deadline = time.Now().Add(time.Duration(adapter.Limits.TimeoutMs) * time.Millisecond)
	}
	attempts := 0
	for {
		attempts++
		reqID := strconv.FormatInt(time.Now().UnixNano(), 10)
		// 规则中的 timeout_ms 必须真正约束 HTTP 调用；否则模型服务进程卡死时
		// 任务会永久停在 RUNNING（只有重试等待会用 deadline）。
		attemptCtx := ctx
		cancel := func() {}
		if !deadline.IsZero() {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return CallResult{}, gatewayTransportError(context.DeadlineExceeded)
			}
			attemptCtx, cancel = context.WithTimeout(ctx, remaining)
		}
		req, err := c.buildRequest(attemptCtx, reqID, adapter, spec, path, in)
		if err != nil {
			cancel()
			return CallResult{}, err
		}
		start := time.Now()
		resp, err := c.http.Do(req)
		dur := time.Since(start)
		if err != nil {
			cancel()
			if c.log != nil {
				fields := map[string]any{
					"request_id": reqID, "endpoint": adapter.Endpoint, "model": adapter.ModelID,
					"method": spec.method, "url": c.baseURL + path, "duration_ms": dur.Milliseconds(),
					"error": truncateLog(err.Error()),
				}
				if traceFile := c.traceFile(ctx); traceFile != "" {
					fields["trace_file"] = traceFile
				}
				c.log.Warn("flashcli", "flashcli.error", fields)
				gatewaytrace.Append(c.log, ctx, "gateway.error", map[string]any{
					"request_id": reqID, "endpoint": adapter.Endpoint, "model": adapter.ModelID,
					"method": spec.method, "url": c.baseURL + path,
					"duration_ms": dur.Milliseconds(), "error": err.Error(),
				})
			}
			return CallResult{}, gatewayTransportError(err)
		}
		// 先完整读出响应体，用于日志记录；随后重置 Body 供解析/错误映射使用。
		raw, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		cancel()
		if readErr != nil {
			if errors.Is(readErr, context.DeadlineExceeded) || errors.Is(readErr, context.Canceled) {
				return CallResult{}, gatewayTransportError(readErr)
			}
			return CallResult{}, fmt.Errorf("openai: read response: %w", readErr)
		}
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			c.emitResponse(ctx, reqID, adapter, resp.StatusCode, resp.Header, raw, false, dur)
			result, err := parseResponse(adapter.Response, resp)
			if err == nil && c.wslPaths {
				translateCallResultPaths(&result)
			}
			return result, err
		}
		c.emitResponse(ctx, reqID, adapter, resp.StatusCode, resp.Header, raw, true, dur)
		callErr := mapError(adapter, resp)
		resp.Body.Close()

		if !callErr.transient || callErr.RetryAfter <= 0 || attempts >= maxTransientAttempts {
			return CallResult{}, callErr
		}
		if !deadline.IsZero() && time.Now().Add(callErr.RetryAfter).After(deadline) {
			return CallResult{}, callErr
		}
		select {
		case <-time.After(callErr.RetryAfter):
		case <-ctx.Done():
			return CallResult{}, callErr
		}
	}
}

// buildRequest 构造一次 HTTP 请求（重试时重新构造以重建 body）。
func (c *Client) buildRequest(ctx context.Context, reqID string, adapter modeladapter.Adapter, spec endpointSpec, path string, in Input) (*http.Request, error) {
	body, contentType, err := c.buildBody(adapter, spec, in)
	if err != nil {
		return nil, err
	}
	fullURL := c.baseURL + path
	if c.log != nil {
		// 记录真实请求体后重建 reader（JSON 落正文；multipart/二进制只落字节数）。
		payload, rerr := io.ReadAll(body)
		if rerr != nil {
			return nil, fmt.Errorf("openai: buffer request body for logging: %w", rerr)
		}
		headers := map[string]string{}
		if contentType != "" {
			headers["Content-Type"] = contentType
		}
		if c.token != "" {
			headers["Authorization"] = "Bearer [redacted]"
			headers["X-Flashcli-Token"] = "[redacted]"
		}
		c.emitRequest(ctx, reqID, adapter, spec.method, fullURL, contentType, in, payload, headers)
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, spec.method, fullURL, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("X-Flashcli-Token", c.token)
	}
	return req, nil
}

// translateFlashserverPaths 把发往 WSL flashserver 的 Windows 盘符绝对路径翻译成
// /mnt/<drive>/...。只转换盘符绝对路径；language/texts 等非路径取值保持原样，
// 避免误伤含反斜杠的文本。multipart 上传（in.Files）由宿主打开，不在此翻译。
func translateFlashserverPaths(in map[string]string) map[string]string {
	if len(in) == 0 {
		return in
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		if execadapter.IsWindowsAbsPath(value) {
			out[key] = execadapter.WindowsToWSL(value)
		} else {
			out[key] = value
		}
	}
	return out
}

// translateResponsePaths 递归把响应里指向 WSL 的 /mnt/<drive>/... 路径转回 Windows
// 盘符路径，使各槽位（分离/擦除/OCR 等）返回的产物路径统一为应用侧可用的 Windows 路径。
// 只转换完整的 WSL 挂载路径字符串，非路径文本保持原样。
func translateResponsePaths(v any) any {
	switch t := v.(type) {
	case string:
		if execadapter.IsWSLPath(t) {
			return execadapter.WSLToWindows(t)
		}
		return t
	case map[string]any:
		for key, value := range t {
			t[key] = translateResponsePaths(value)
		}
		return t
	case []any:
		for i, value := range t {
			t[i] = translateResponsePaths(value)
		}
		return t
	default:
		return v
	}
}

// translateCallResultPaths 对解析后的 JSON 对象做入站路径回翻译。
func translateCallResultPaths(result *CallResult) {
	if result == nil || result.Object == nil {
		return
	}
	translateResponsePaths(result.Object)
}

// buildBody 依据端点和规则构造请求体。
func (c *Client) buildBody(adapter modeladapter.Adapter, spec endpointSpec, in Input) (io.Reader, string, error) {
	values := in.Values
	if c.wslPaths {
		values = translateFlashserverPaths(in.Values)
	}
	if values == nil {
		values = map[string]string{}
	}
	switch adapter.Endpoint {
	case "chat":
		return c.buildChat(adapter, values)
	case "audio_speech":
		return c.buildJSON(adapter, values, c.speechBody(adapter, values))
	case "audio_transcription", "audio_translation":
		return c.buildAudioMultipart(adapter, values, in.Files)
	case "ocr", "ocr_batch":
		return c.buildJSON(adapter, values, c.customBody(adapter, values))
	case "video_erase":
		return c.buildJSON(adapter, values, c.customBody(adapter, values))
	case "audio_separations":
		return c.buildJSON(adapter, values, c.separationBody(adapter, values))
	default:
		return nil, "", fmt.Errorf("openai: unsupported endpoint %q", adapter.Endpoint)
	}
}

func (c *Client) buildJSON(adapter modeladapter.Adapter, values map[string]string, payload map[string]any) (io.Reader, string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, "", err
	}
	return bytes.NewReader(raw), "application/json", nil
}

// chatBody 构造 /v1/chat/completions 的 JSON 体。
func (c *Client) buildChat(adapter modeladapter.Adapter, values map[string]string) (io.Reader, string, error) {
	payload := map[string]any{"model": adapter.ModelID}

	messages := []map[string]any{}
	if adapter.Request.SystemPrompt != "" {
		messages = append(messages, map[string]any{"role": "system", "content": expand(adapter.Request.SystemPrompt, values)})
	} else if adapter.Request.SystemPromptFile != "" {
		prompt, err := c.readPrompt(expand(adapter.Request.SystemPromptFile, values))
		if err != nil {
			return nil, "", err
		}
		messages = append(messages, map[string]any{"role": "system", "content": prompt})
	}

	userContent, err := c.userContent(adapter, values)
	if err != nil {
		return nil, "", err
	}
	if userContent != nil {
		messages = append(messages, map[string]any{"role": "user", "content": userContent})
	}
	if len(messages) > 0 {
		payload["messages"] = messages
	}
	mergeParameters(payload, adapter.Request.Parameters, values)
	mergeExtra(payload, adapter.Request.Extra, values)
	return c.buildJSON(adapter, values, payload)
}

func (c *Client) userContent(adapter modeladapter.Adapter, values map[string]string) (any, error) {
	if len(adapter.Request.Images) > 0 {
		parts := []map[string]any{}
		if adapter.Request.UserTemplate != "" {
			parts = append(parts, map[string]any{"type": "text", "text": expand(adapter.Request.UserTemplate, values)})
		}
		for _, image := range adapter.Request.Images {
			parts = append(parts, map[string]any{
				"type":      "image_url",
				"image_url": map[string]any{"url": expand(image, values)},
			})
		}
		return parts, nil
	}
	if adapter.Request.UserTemplate != "" {
		return expand(adapter.Request.UserTemplate, values), nil
	}
	return nil, nil
}

// speechBody 构造 /v1/audio/speech 的 JSON 体。
func (c *Client) speechBody(adapter modeladapter.Adapter, values map[string]string) map[string]any {
	payload := map[string]any{"model": adapter.ModelID}
	if s := adapter.Request.Speech; s != nil {
		setIf := func(key, val string) {
			if val != "" {
				payload[key] = expand(val, values)
			}
		}
		setIf("input", s.Input)
		setIf("reference_audio", s.ReferenceAudio)
		setIf("reference_text", s.ReferenceText)
		setIf("language", s.Language)
		setIf("response_format", s.ResponseFormat)
		setIf("speed", s.Speed)
		setIf("instructions", s.Instructions)
	}
	mergeParameters(payload, adapter.Request.Parameters, values)
	mergeExtra(payload, adapter.Request.Extra, values)
	return payload
}

// customBody 构造 OCR / 视频擦除等自定义路径的 JSON 体（正文不含 model）。
func (c *Client) customBody(adapter modeladapter.Adapter, values map[string]string) map[string]any {
	payload := map[string]any{}
	if len(adapter.Request.Images) > 0 {
		images := make([]string, 0, len(adapter.Request.Images))
		for _, image := range adapter.Request.Images {
			images = append(images, expand(image, values))
		}
		payload["images"] = images
	}
	if adapter.Request.Video != "" {
		payload["video"] = expand(adapter.Request.Video, values)
	}
	if adapter.Request.Mask != "" {
		payload["mask"] = expand(adapter.Request.Mask, values)
	}
	mergeParameters(payload, adapter.Request.Parameters, values)
	mergeExtra(payload, adapter.Request.Extra, values)
	return payload
}

// separationBody 构造 /v1/audio/separations 的 JSON 体（正文不含 model）。
func (c *Client) separationBody(adapter modeladapter.Adapter, values map[string]string) map[string]any {
	payload := map[string]any{}
	mergeParameters(payload, adapter.Request.Parameters, values)
	mergeExtra(payload, adapter.Request.Extra, values)
	return payload
}

// buildAudioMultipart 构造转写/翻译的 multipart 体。
func (c *Client) buildAudioMultipart(adapter modeladapter.Adapter, values map[string]string, files map[string]string) (io.Reader, string, error) {
	filePath := files["file"]
	if filePath == "" {
		return nil, "", errors.New("openai: audio file required")
	}
	file, err := os.Open(filePath)
	if err != nil {
		return nil, "", fmt.Errorf("openai: open audio file: %w", err)
	}
	defer file.Close()

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, err := writer.CreateFormFile("file", filepath.Base(filePath))
	if err != nil {
		return nil, "", err
	}
	if _, err := io.Copy(part, file); err != nil {
		return nil, "", err
	}
	_ = writer.WriteField("model", adapter.ModelID)
	if adapter.Request.Audio != nil && adapter.Request.Audio.Language != "" {
		_ = writer.WriteField("language", expand(adapter.Request.Audio.Language, values))
	}
	for key, value := range adapter.Request.Parameters {
		writeMultipartField(writer, key, value)
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return &buf, writer.FormDataContentType(), nil
}

// writeMultipartField 写一个 multipart 字段；数组按带方括号的重复字段
// （`key[]=value`）编码，与 flashserver 契约一致。
func writeMultipartField(writer *multipart.Writer, key string, value any) {
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			_ = writer.WriteField(key+"[]", fmt.Sprintf("%v", item))
		}
	case []string:
		for _, item := range v {
			_ = writer.WriteField(key+"[]", item)
		}
	default:
		_ = writer.WriteField(key, fmt.Sprintf("%v", value))
	}
}

func (c *Client) readPrompt(path string) (string, error) {
	if !filepath.IsAbs(path) && c.promptRoot != "" {
		path = filepath.Join(c.promptRoot, path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("openai: read prompt file: %w", err)
	}
	return string(raw), nil
}

// parseResponse 按 response 规则解析成功响应。
func parseResponse(rule modeladapter.ResponseRule, resp *http.Response) (CallResult, error) {
	switch rule.Type {
	case "audio":
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			return CallResult{}, err
		}
		return CallResult{Audio: data, MediaType: resp.Header.Get("Content-Type")}, nil
	case "text", "json":
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return CallResult{}, err
		}
		var doc any
		if err := json.Unmarshal(raw, &doc); err != nil {
			return CallResult{}, fmt.Errorf("openai: decode response: %w", err)
		}
		if rule.Type == "text" {
			value := extractPath(doc, rule.Path)
			text := valueString(value)
			if rule.Trim {
				text = strings.TrimSpace(text)
			}
			return CallResult{Text: text}, nil
		}
		obj := map[string]any{}
		if len(rule.Fields) > 0 {
			for name, path := range rule.Fields {
				obj[name] = extractPath(doc, path)
			}
		} else if rule.Path != "" {
			if object, ok := extractPath(doc, rule.Path).(map[string]any); ok {
				obj = object
			}
		} else if top, ok := doc.(map[string]any); ok {
			obj = top
		}
		return CallResult{Object: obj}, nil
	default:
		return CallResult{}, fmt.Errorf("openai: unsupported response type %q", rule.Type)
	}
}

// mapError 把错误响应映射到安全错误码。
func mapError(adapter modeladapter.Adapter, resp *http.Response) *CallError {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	code := ""
	message := ""
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil {
		code = envelope.Error.Code
		message = envelope.Error.Message
	}
	if code == "" {
		var flat struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(raw, &flat); err == nil {
			code = flat.Code
		}
	}
	if message == "" {
		// TTS/部分 bundle 用 FastAPI 信封 {"detail":"..."}，无 code。
		var detail struct {
			Detail string `json:"detail"`
		}
		if err := json.Unmarshal(raw, &detail); err == nil {
			message = detail.Detail
		}
	}
	if code == "" {
		code = httpStatusFallbackCode(resp.StatusCode)
	}

	if code == "request_timeout" {
		// 自定义路由的 request_timeout 是网关执行超时，不是能力未验证；
		// 不能按瞬时错误自动重放，否则会在上游仍处理时排入重复长请求。
		return &CallError{
			Code:       domain.ErrorCode(domain.ExecCodeGatewayTimeout),
			MessageKey: "task.model_timeout",
			Message:    message,
			Retryable:  true,
		}
	}
	target := adapter.Errors[code]
	if target == "" {
		target = string(gatewayCode(code, resp.StatusCode))
	}
	info := errorInfo(domain.ErrorCode(target), resp.StatusCode)
	info.RetryAfter = retryAfter(resp.Header)
	transient := transientGatewayCode(code)
	if transient && info.RetryAfter <= 0 {
		info.RetryAfter = defaultRetryAfter
	}
	return &CallError{
		Code:       info.Code,
		MessageKey: info.MessageKey,
		Message:    message,
		Retryable:  info.Retryable || info.RetryAfter > 0,
		RetryAfter: info.RetryAfter,
		transient:  transient,
	}
}

// gatewayTransportError 将 HTTP 传输层错误映射为安全错误；超时与普通断连分开，
// 避免把网关/模型请求超时误报为“能力未验证”。
func gatewayTransportError(err error) *CallError {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return &CallError{
			Code: domain.ErrorCode(domain.ExecCodeGatewayTimeout), MessageKey: "task.model_timeout",
			Message: err.Error(), Retryable: true,
		}
	}
	var netErr interface{ Timeout() bool }
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &CallError{
			Code: domain.ErrorCode(domain.ExecCodeGatewayTimeout), MessageKey: "task.model_timeout",
			Message: err.Error(), Retryable: true,
		}
	}
	return &CallError{
		Code: domain.ErrorCodeCapabilityUnverified, MessageKey: "error.capability_unverified",
		Message: err.Error(), Retryable: true,
	}
}

// transientGatewayCode 覆盖模型启动/服务临时错误：
//   - model_preparing/model_starting 是正常冷启动；
//   - model_start_failed/server_error/inference_failed/separation_failed 可能由
//     上一次模型进程崩溃或资源释放延迟导致，退避后重试通常可恢复。
func transientGatewayCode(code string) bool {
	switch code {
	case "model_preparing", "model_starting", "model_start_failed",
		"server_error", "internal_error", "inference_failed",
		"separation_failed", "not_ready", "server_busy":
		return true
	default:
		return false
	}
}

// gatewayCode 是内置的网关错误码 → 安全码映射（adapter.Errors 优先）。
func gatewayCode(code string, status int) domain.ErrorCode {
	switch code {
	case "request_timeout":
		return domain.ErrorCode(domain.ExecCodeGatewayTimeout)
	case "model_not_found":
		return domain.ErrorCodeModelNotInstalled
	case "invalid_api_key":
		return domain.ErrorCodeLocalAuthRequired
	case "invalid_request_error", "model_conflict", "model_required", "invalid_model",
		"unsupported_parameter", "invalid_json", "invalid_multipart", "method_not_allowed",
		"request_too_large", "audio_too_long", "invalid_input", "unsupported_audio_format",
		"unsupported_stem", "file_not_found", "video_required", "mask_required",
		"invalid_video", "invalid_image", "invalid_archive", "image_required",
		"invalid_image_source", "image_not_found", "unsupported_image_type",
		"too_many_images", "batch_too_large", "duplicate_id":
		return domain.ErrorCodeInvalidRequest
	case "queue_full", "no_placement", "no_compatible_runtime", "resource_exhausted",
		"model_busy", "rate_limit_error", "model_overloaded":
		return domain.ErrorCodeResourceExhausted
	case "unsupported_capability", "model_not_servable", "capability_not_implemented",
		"custom_websocket_unsupported", "model_start_failed", "proxy_error",
		"catalog_unavailable", "model_preparing", "model_starting", "server_error",
		"internal_error", "inference_failed", "separation_failed", "not_ready",
		"server_busy", "unsupported_separation_capability":
		return domain.ErrorCodeCapabilityUnverified
	default:
		if status == http.StatusNotFound {
			return domain.ErrorCodeNotFound
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return domain.ErrorCodeLocalAccessDenied
		}
		return domain.ErrorCodeCapabilityUnverified
	}
}

func httpStatusFallbackCode(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return "invalid_request_error"
	case http.StatusUnauthorized, http.StatusForbidden:
		return "invalid_api_key"
	case http.StatusNotFound:
		return "model_not_found"
	case http.StatusTooManyRequests:
		return "queue_full"
	default:
		return "server_error"
	}
}

type mappedInfo struct {
	Code       domain.ErrorCode
	MessageKey string
	Retryable  bool
	RetryAfter time.Duration
}

func errorInfo(code domain.ErrorCode, status int) mappedInfo {
	info := mappedInfo{Code: code, MessageKey: "error.unknown"}
	switch code {
	case domain.ErrorCode(domain.ExecCodeGatewayTimeout):
		info.MessageKey = "task.model_timeout"
		info.Retryable = true
	case domain.ErrorCodeModelNotInstalled:
		info.MessageKey = "error.model_not_installed"
	case domain.ErrorCodeInvalidRequest:
		info.MessageKey = "error.invalid_request"
	case domain.ErrorCodeResourceExhausted:
		info.MessageKey = "error.resource_exhausted"
		info.Retryable = true
	case domain.ErrorCodeLocalAuthRequired:
		info.MessageKey = "error.local_auth_required"
	case domain.ErrorCodeLocalAccessDenied:
		info.MessageKey = "error.local_access_denied"
	case domain.ErrorCodeNotFound:
		info.MessageKey = "error.not_found"
	case domain.ErrorCodeCapabilityUnverified:
		info.MessageKey = "error.capability_unverified"
	}
	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
		info.Retryable = true
	}
	return info
}

func retryAfter(header http.Header) time.Duration {
	raw := header.Get("Retry-After")
	if raw == "" {
		return 0
	}
	if sec, err := strconv.Atoi(raw); err == nil && sec >= 0 {
		return time.Duration(sec) * time.Second
	}
	if t, err := http.ParseTime(raw); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// expand 替换模板中的 `{{key}}` 占位符；未知键保持原样。
func expand(template string, values map[string]string) string {
	if template == "" || len(values) == 0 {
		return template
	}
	replacer := make([]string, 0, len(values)*2)
	for key, value := range values {
		replacer = append(replacer, "{{"+key+"}}", value)
	}
	return strings.NewReplacer(replacer...).Replace(template)
}

func mergeParameters(payload map[string]any, parameters map[string]any, values map[string]string) {
	for key, value := range parameters {
		if str, ok := value.(string); ok {
			payload[key] = expand(str, values)
		} else {
			payload[key] = value
		}
	}
}

func mergeExtra(payload map[string]any, extra map[string]any, values map[string]string) {
	for key, value := range extra {
		if str, ok := value.(string); ok {
			payload[key] = expand(str, values)
		} else {
			payload[key] = value
		}
	}
}

// extractPath 支持 a.b 与数组下标 a.0 的取值路径。
func extractPath(doc any, path string) any {
	if path == "" {
		return doc
	}
	segments := strings.Split(path, ".")
	var current any = doc
	for _, segment := range segments {
		switch node := current.(type) {
		case map[string]any:
			current = node[segment]
		case []any:
			index, err := strconv.Atoi(segment)
			if err != nil || index < 0 || index >= len(node) {
				return nil
			}
			current = node[index]
		default:
			return nil
		}
	}
	return current
}

func valueString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprintf("%v", v)
		}
		return string(raw)
	}
}
