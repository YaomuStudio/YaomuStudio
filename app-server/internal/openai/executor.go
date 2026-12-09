package openai

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/execadapter"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

// 与 scheduler.adapterForTask 的适配器 ID 对齐；只有这些槽位由本执行器处理。
const (
	asrAdapterID        = "asr"
	translateAdapterID  = "translate"
	voiceCloneAdapterID = "voice_clone"
	separateAdapterID   = "separate"
	ocrAdapterID        = "ocr"
)

// asrOutputName 是 04 节点产物契约要求的唯一 UTF-8 SRT 文件名。
const asrOutputName = "source.srt"

// voiceCloneOutputName 是 07 句级克隆的默认产物名。
const voiceCloneOutputName = "candidate.wav"

// isHandled 判断该请求是否由本执行器承接。
// voice_clone 只承接句级重抽（text 存在且非脚本整轨）；整轨/脚本仍回落 Runner。
func isHandled(adapterID string, params map[string]any) bool {
	switch adapterID {
	case asrAdapterID, translateAdapterID, separateAdapterID, ocrAdapterID:
		return true
	case voiceCloneAdapterID:
		if op, _ := params["op"].(string); op == "script" {
			return false
		}
		_, hasText := params["text"].(string)
		return hasText
	default:
		return false
	}
}

// Executor 用 OpenAI 网关执行 asr / translate / ocr / voice_clone / separation
// 槽位，实现 scheduler.Executor 接口。其余适配器由 Router 回落到进程 Runner。
type Executor struct {
	client   *Client
	registry *modeladapter.Registry
	// modelResolver 返回槽位在应用内选中的模型（空表示用规则默认），执行时覆盖 model_id。
	modelResolver func(slot string) string
	// recovery 在模型进程启动失败后清理本地模型服务，避免网关重试一直命中坏实例。
	recovery func(ctx context.Context, slot, model string) error
}

// ExecutorOption 配置 Executor。
type ExecutorOption func(*Executor)

// WithModelResolver 注入「槽位 → 选中模型」解析器，用于应用内替换模型。
func WithModelResolver(fn func(slot string) string) ExecutorOption {
	return func(e *Executor) { e.modelResolver = fn }
}

// WithModelRecovery 注入模型进程异常后的恢复动作（如卸载驻留实例后重试）。
func WithModelRecovery(fn func(ctx context.Context, slot, model string) error) ExecutorOption {
	return func(e *Executor) { e.recovery = fn }
}

func modelStartFailure(err error) bool {
	var callErr *CallError
	if !errors.As(err, &callErr) {
		return false
	}
	if callErr.Code != domain.ErrorCodeCapabilityUnverified {
		return false
	}
	message := strings.ToLower(callErr.Message)
	return strings.Contains(message, "model_start_failed") ||
		strings.Contains(message, "serve process") ||
		strings.Contains(message, "inference_failed") ||
		strings.Contains(message, "exited")
}

// NewExecutor 构造 OpenAI HTTP 执行器。
func NewExecutor(client *Client, registry *modeladapter.Registry, opts ...ExecutorOption) *Executor {
	e := &Executor{client: client, registry: registry}
	for _, opt := range opts {
		opt(e)
	}
	return e
}

// Execute 按适配器分发到对应数据链路；返回的 Result 绑定必须与请求一致。
func (e *Executor) Execute(ctx context.Context, req execadapter.Request, progress execadapter.ProgressFunc, logf execadapter.LogFunc) execadapter.Result {
	binding := execadapter.Binding{
		Workspace: req.Workspace, ServerEpoch: req.ServerEpoch,
		TaskID: req.TaskID, StepID: req.StepID, Attempt: req.Attempt,
	}
	if !isHandled(req.Adapter.ID, req.Params) {
		return execadapter.Result{
			Error:     &execadapter.ExecError{Code: string(domain.ErrorCodeInvalidRequest), Message: "adapter not handled", Retryable: false},
			Binding:   binding,
			OutputDir: req.OutputDir,
		}
	}
	switch req.Adapter.ID {
	case asrAdapterID:
		return e.executeASR(ctx, req, binding, progress, logf)
	case translateAdapterID:
		return e.executeTranslate(ctx, req, binding, progress, logf)
	case voiceCloneAdapterID:
		return e.executeVoiceClone(ctx, req, binding, progress, logf)
	case separateAdapterID:
		return e.executeSeparate(ctx, req, binding, progress, logf)
	case ocrAdapterID:
		return e.executeOCR(ctx, req, binding, progress, logf)
	default:
		return execadapter.Result{
			Error:     &execadapter.ExecError{Code: string(domain.ErrorCodeInvalidRequest), Message: "adapter not handled", Retryable: false},
			Binding:   binding,
			OutputDir: req.OutputDir,
		}
	}
}

func (e *Executor) executeASR(ctx context.Context, req execadapter.Request, binding execadapter.Binding, progress execadapter.ProgressFunc, logf execadapter.LogFunc) execadapter.Result {
	// asr_ocr = ASR 转写 + OCR 字幕校正（文本/时间戳）；见 extract_asr_ocr.go。
	if extractModeOf(req.Params) == string(domain.ExtractModeASROCR) {
		return e.executeExtractASROCR(ctx, req, binding, progress, logf)
	}
	srt, execErr := e.transcribe(ctx, req, logf)
	if execErr != nil {
		return execadapter.Result{Error: execErr, Binding: binding, OutputDir: req.OutputDir}
	}
	if err := writeOutput(req.OutputDir, asrOutputName, srt); err != nil {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeWorkerExited), Message: "write asr srt failed", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	if progress != nil {
		progress("asr", 1, 1)
	}
	return execadapter.Result{Binding: binding, OutputDir: req.OutputDir, Outputs: []execadapter.Output{{RelPath: asrOutputName, SizeBytes: int64(len(srt))}}}
}

// transcribe 跑一次网关 ASR 并返回 SRT 文本（不落盘）。供 ASR 与 ASR+OCR 复用。
func (e *Executor) transcribe(ctx context.Context, req execadapter.Request, logf execadapter.LogFunc) (string, *execadapter.ExecError) {
	adapter, ok := e.adapterForSlot("asr")
	if !ok {
		return "", &execadapter.ExecError{Code: string(domain.ErrorCodeCapabilityUnverified), Message: "no asr adapter rule", Retryable: false}
	}
	audioPath, _ := req.Params["input"].(string)
	if strings.TrimSpace(audioPath) == "" {
		return "", &execadapter.ExecError{Code: string(domain.ErrorCodeInvalidRequest), Message: "asr input audio missing", Retryable: false}
	}
	language, _ := req.Params["language"].(string)
	// 网关 ASR 只接受 wav/flac/ogg/mp3；视频输入先抽成 16k 单声道 WAV。
	if wavPath, convErr := ensureAudioWAV(ctx, audioPath, req.OutputDir, "asr-input", 16000, 1); convErr != nil {
		return "", &execadapter.ExecError{Code: string(domain.ErrorCodeInvalidRequest), Message: convErr.Error(), Retryable: false}
	} else {
		audioPath = wavPath
	}
	if logf != nil {
		logf("runner", "asr via flashcli gateway", 1)
	}
	srt, err := e.client.TranscribeSRT(ctx, adapter, audioPath, language)
	if err != nil && e.recovery != nil && modelStartFailure(err) {
		// ASR 也会因残留模型实例启动失败；清理驻留实例后重试一次。
		if recoveryErr := e.recovery(ctx, "asr", adapter.ModelID); recoveryErr == nil {
			srt, err = e.client.TranscribeSRT(ctx, adapter, audioPath, language)
		}
	}
	if err != nil {
		return "", callFailure(err)
	}
	return srt, nil
}

func (e *Executor) executeTranslate(ctx context.Context, req execadapter.Request, binding execadapter.Binding, progress execadapter.ProgressFunc, logf execadapter.LogFunc) execadapter.Result {
	adapter, ok := e.adapterForSlot("translate")
	if !ok {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeCapabilityUnverified), Message: "no translate adapter rule", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	sourceSRT, _ := req.Params["subtitle_url"].(string)
	if strings.TrimSpace(sourceSRT) == "" {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeInvalidRequest), Message: "translate source subtitle missing", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	language, _ := req.Params["language"].(string)
	if logf != nil {
		logf("runner", "translate via flashcli gateway", 1)
	}
	srt, err := e.client.TranslateSRT(ctx, adapter, sourceSRT, language)
	if err != nil && e.recovery != nil && modelStartFailure(err) {
		// 06 的模型进程卡死时，先清理驻留实例再重试一次；避免整轮组合测试
		// 因为上一次模型进程残留而连续失败。
		if recoveryErr := e.recovery(ctx, "translate", adapter.ModelID); recoveryErr == nil {
			srt, err = e.client.TranslateSRT(ctx, adapter, sourceSRT, language)
		}
	}
	if err != nil {
		return execadapter.Result{Error: callFailure(err), Binding: binding, OutputDir: req.OutputDir}
	}
	if err := writeOutput(req.OutputDir, translateOutputName, srt); err != nil {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeWorkerExited), Message: "write translated srt failed", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	if progress != nil {
		progress("translate", 1, 1)
	}
	return execadapter.Result{Binding: binding, OutputDir: req.OutputDir, Outputs: []execadapter.Output{{RelPath: translateOutputName, SizeBytes: int64(len(srt))}}}
}

func (e *Executor) executeVoiceClone(ctx context.Context, req execadapter.Request, binding execadapter.Binding, progress execadapter.ProgressFunc, logf execadapter.LogFunc) execadapter.Result {
	adapter, ok := e.adapterForSlot("voice-clone")
	if !ok {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeCapabilityUnverified), Message: "no voice_clone adapter rule", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	text, _ := req.Params["text"].(string)
	if strings.TrimSpace(text) == "" {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeInvalidRequest), Message: "voice clone text missing", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	voicePath, _ := req.Params["voice_path"].(string)
	if strings.TrimSpace(voicePath) == "" {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeInvalidRequest), Message: "voice clone reference audio missing", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	outName := voiceCloneOutputName
	if name, _ := req.Params["out"].(string); strings.TrimSpace(name) != "" {
		outName = filepath.Base(name)
	}

	// 按原文时间窗切出参考音频（对齐旧 Runner 的 slice_reference_wav）。
	referenceAudio := voicePath
	startMs, hasStart := int64Param(req.Params, "start_ms")
	endMs, hasEnd := int64Param(req.Params, "end_ms")
	if hasStart && hasEnd {
		slicePath := filepath.Join(req.OutputDir, "ref-slice.wav")
		if err := sliceReferenceAudio(ctx, voicePath, slicePath, startMs, endMs); err != nil {
			return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeInvalidRequest), Message: err.Error(), Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
		}
		// 切片由本地 ffmpeg 生成（默认可能 0600）；flashserver 以独立用户读取
		// reference_audio，必须让网关可读，否则会被判为 not decodable。
		_ = os.Chmod(slicePath, 0o644)
		referenceAudio = slicePath
	}

	values := stringValues(req.Params)
	values["voice_path"] = referenceAudio
	if logf != nil {
		logf("runner", "voice clone via flashcli gateway", 1)
	}
	result, err := e.client.Invoke(ctx, adapter, Input{Values: values})
	if err != nil && hasStart && hasEnd && referenceAudio != voicePath {
		// 部分 OmniVoice 版本对某些参考切片长度存在 split-K 形状限制；另一些
		// 服务端错误会在整段参考上恢复。回退前必须保证 reference_audio 是音频：
		// 克隆单链路没有分离音轨时 voicePath 可能是视频，直接回退会被网关拒绝。
		fallbackRef := voicePath
		fallbackReady := true
		if !isLikelyAudioFile(voicePath) {
			fallbackRef = filepath.Join(req.OutputDir, "ref-full.wav")
			if extractErr := extractAudio(ctx, voicePath, fallbackRef); extractErr != nil {
				fallbackReady = false
			} else {
				_ = os.Chmod(fallbackRef, 0o644)
			}
		}
		if fallbackReady {
			fallback := make(map[string]string, len(values))
			for key, value := range values {
				fallback[key] = value
			}
			fallback["voice_path"] = fallbackRef
			// 保留 original_text，让 adapter 的 {{original_text}} 模板正常展开；
			// 删除它会留下字面量占位符并被网关当作参考文本。
			if retried, retryErr := e.client.Invoke(ctx, adapter, Input{Values: fallback}); retryErr == nil {
				result, err = retried, nil
			}
		}
	}
	if err != nil {
		return execadapter.Result{Error: callFailure(err), Binding: binding, OutputDir: req.OutputDir}
	}
	if len(result.Audio) == 0 {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeCapabilityUnverified), Message: "voice clone returned no audio", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	// 时长动态调整：开启且已知目标时窗时，把生成音频伸缩到目标时长（限速 0.80–1.35x）。
	if adjustDuration, _ := req.Params["adjust_duration"].(bool); adjustDuration && hasStart && hasEnd && endMs > startMs {
		outAbs := filepath.Join(req.OutputDir, outName)
		if err := stretchAudioToDuration(ctx, result.Audio, endMs-startMs, outAbs); err != nil {
			return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeCapabilityUnverified), Message: "voice clone duration adjust failed: " + err.Error(), Retryable: true}, Binding: binding, OutputDir: req.OutputDir}
		}
		size := int64(0)
		if info, statErr := os.Stat(outAbs); statErr == nil {
			size = info.Size()
		}
		if progress != nil {
			progress("voice_clone", 1, 1)
		}
		return execadapter.Result{Binding: binding, OutputDir: req.OutputDir, Outputs: []execadapter.Output{{RelPath: outName, SizeBytes: size}}}
	}
	if err := writeBytes(req.OutputDir, outName, result.Audio); err != nil {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeWorkerExited), Message: "write clone audio failed", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	if progress != nil {
		progress("voice_clone", 1, 1)
	}
	return execadapter.Result{Binding: binding, OutputDir: req.OutputDir, Outputs: []execadapter.Output{{RelPath: outName, SizeBytes: int64(len(result.Audio))}}}
}

// int64Param 读取 int64 参数（兼容 JSON 解码的 float64 / int / int64 / string）。
func int64Param(params map[string]any, key string) (int64, bool) {
	switch v := params[key].(type) {
	case int64:
		return v, true
	case int:
		return int64(v), true
	case float64:
		if v < 0 || v != float64(int64(v)) {
			return 0, false
		}
		return int64(v), true
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return 0, false
		}
		return n, true
	default:
		return 0, false
	}
}

func (e *Executor) executeSeparate(ctx context.Context, req execadapter.Request, binding execadapter.Binding, progress execadapter.ProgressFunc, logf execadapter.LogFunc) execadapter.Result {
	adapter, ok := e.adapterForSlot("separation")
	if !ok {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeCapabilityUnverified), Message: "no separation adapter rule", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	input, _ := req.Params["input"].(string)
	if strings.TrimSpace(input) == "" {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeInvalidRequest), Message: "separation input audio missing", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	// 网关分离端点只接受 wav/mp3；视频输入先抽成 44.1k 立体声 WAV。
	if wavInput, convErr := ensureAudioWAV(ctx, input, req.OutputDir, "separate-input", 44100, 2); convErr != nil {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeInvalidRequest), Message: convErr.Error(), Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	} else {
		input = wavInput
	}
	if logf != nil {
		logf("runner", "separation via flashcli gateway", 1)
	}
	stems, err := e.client.Separate(ctx, adapter, input, req.OutputDir)
	if err != nil {
		return execadapter.Result{Error: callFailure(err), Binding: binding, OutputDir: req.OutputDir}
	}
	outputs := make([]execadapter.Output, 0, len(stems))
	for _, stem := range stems {
		relPath := filepath.Base(stem.Path)
		fullPath := filepath.Join(req.OutputDir, relPath)
		info, err := os.Stat(fullPath)
		if err != nil {
			return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeWorkerExited), Message: "separation stem missing", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
		}
		media := map[string]any{"role": stemRole(stem.Type), "format_name": stem.Format}
		if stem.DurationMs > 0 {
			media["duration"] = strconv.FormatFloat(float64(stem.DurationMs)/1000, 'f', 3, 64)
			media["streams"] = []any{map[string]any{"codec_type": "audio", "sample_rate": "44100"}}
		}
		outputs = append(outputs, execadapter.Output{RelPath: relPath, SizeBytes: info.Size(), Media: media})
	}
	if progress != nil {
		progress("separate", 1, 1)
	}
	return execadapter.Result{Binding: binding, OutputDir: req.OutputDir, Outputs: outputs}
}

// stemRole 把分离 stem 类型映射到 Core 产物角色。
func stemRole(stemType string) string {
	switch stemType {
	case "voice":
		return "vocals"
	case "ambience":
		return "background"
	default:
		return ""
	}
}

// stringValues 只取字符串参数作为占位符取值（跳过时间窗/版本等非字符串键）。
func stringValues(params map[string]any) map[string]string {
	values := make(map[string]string, len(params))
	for key, value := range params {
		if s, ok := value.(string); ok {
			values[key] = s
		}
	}
	return values
}

func (e *Executor) adapterForSlot(slot string) (modeladapter.Adapter, bool) {
	adapters := e.registry.ListForSlot(slot)
	if len(adapters) == 0 {
		return modeladapter.Adapter{}, false
	}
	adapter := adapters[0]
	// 应用内替换模型：覆盖规则默认 model_id（同一 OpenAI 契约下直接换模型）。
	if e.modelResolver != nil {
		if model := strings.TrimSpace(e.modelResolver(slot)); model != "" {
			adapter.ModelID = model
		}
	}
	return adapter, true
}

func writeOutput(dir, name, content string) error {
	if dir == "" {
		return fmt.Errorf("output dir empty")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600)
}

func writeBytes(dir, name string, data []byte) error {
	if dir == "" {
		return fmt.Errorf("output dir empty")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), data, 0o600)
}

// callFailure 把传输层错误映射为执行器安全错误（Code 直接是领域错误码）。
func callFailure(err error) *execadapter.ExecError {
	if callErr, ok := err.(*CallError); ok {
		return &execadapter.ExecError{Code: string(callErr.Code), Message: callErr.MessageKey, Retryable: callErr.Retryable}
	}
	return &execadapter.ExecError{Code: string(domain.ErrorCodeCapabilityUnverified), Message: "error.capability_unverified", Retryable: true}
}

// Fallback 处理非 asr/translate 适配器（通常是进程 Runner 的 execadapter.RoutingHolder）。
type Fallback interface {
	Execute(ctx context.Context, req execadapter.Request, progress execadapter.ProgressFunc, logf execadapter.LogFunc) execadapter.Result
}

// Router 按适配器把执行路由到 HTTP 执行器或回落执行器。
type Router struct {
	http     *Executor
	fallback Fallback
}

// NewRouter 构造路由执行器；fallback 为 nil 时未承接任务直接返回错误。
func NewRouter(http *Executor, fallback Fallback) *Router {
	return &Router{http: http, fallback: fallback}
}

// Execute 实现 scheduler.Executor 接口。
func (r *Router) Execute(ctx context.Context, req execadapter.Request, progress execadapter.ProgressFunc, logf execadapter.LogFunc) execadapter.Result {
	if isHandled(req.Adapter.ID, req.Params) {
		return r.http.Execute(ctx, req, progress, logf)
	}
	if r.fallback == nil {
		return execadapter.Result{
			Error: &execadapter.ExecError{Code: string(domain.ErrorCodeCapabilityUnverified), Message: "no executor for adapter", Retryable: false},
			Binding: execadapter.Binding{
				Workspace: req.Workspace, ServerEpoch: req.ServerEpoch,
				TaskID: req.TaskID, StepID: req.StepID, Attempt: req.Attempt,
			},
			OutputDir: req.OutputDir,
		}
	}
	return r.fallback.Execute(ctx, req, progress, logf)
}
