package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/execadapter"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

const (
	// ocrOutputName 是 04 节点产物契约要求的唯一 UTF-8 SRT 文件名。
	ocrOutputName = "source.srt"
	// ocrPositionsName / ocrSubtitlePositionsName 是 05 擦除定位产物。
	ocrPositionsName         = "srt_positions.json"
	ocrSubtitlePositionsName = "subtitle_positions.json"
	// ocrWindowSeconds 控制单次 ffmpeg 抽帧窗口，避免长视频一次性落盘。
	ocrWindowSeconds = 12.0
	// ocrBatchSize 与 flashserver 默认 max_images 对齐。
	ocrBatchSize = 8
)

// executeOCR 走 flashserver 网关的 /v1/ocr 完成 04 OCR 提取：
// ffmpeg 按窗口抽帧 → 批量 OCR → 连续帧合并为字幕 cue → source.srt；
// 同时输出 srt_positions.json / subtitle_positions.json 供 05 擦除定位。
func (e *Executor) executeOCR(ctx context.Context, req execadapter.Request, binding execadapter.Binding, progress execadapter.ProgressFunc, logf execadapter.LogFunc) execadapter.Result {
	adapter, ok := e.adapterForSlot("ocr")
	if !ok {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeCapabilityUnverified), Message: "no ocr adapter rule", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	input, _ := req.Params["input"].(string)
	if strings.TrimSpace(input) == "" {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeInvalidRequest), Message: "ocr input video missing", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	if strings.TrimSpace(req.OutputDir) == "" {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeInvalidRequest), Message: "ocr output dir missing", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	meta, err := probeOCRVideo(ctx, input)
	if err != nil {
		if logf != nil {
			logf("runner", "OCR 无法读取视频信息: "+err.Error(), 1)
		}
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeInvalidRequest), Message: "ocr input is not a readable video", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	duration := meta.Duration
	fps := ocrSampleFPS(req.Params)
	interval := 1.0 / fps
	if interval <= 0 {
		interval = 0.5
	}
	windows := int(math.Ceil(duration / ocrWindowSeconds))
	if windows < 1 {
		windows = 1
	}
	if logf != nil {
		logf("runner", fmt.Sprintf("OCR 开始：视频 %.1fs，%d 段，抽帧 %.0f fps", duration, windows, fps), 1)
	}
	workRoot := filepath.Join(req.OutputDir, "_ocr_frames")
	cleanupFrames := true
	defer func() {
		if cleanupFrames {
			_ = os.RemoveAll(workRoot)
		}
	}()

	builder := newCueBuilder(interval)
	framesSeen := 0
	warmedUp := false
	for window := 0; window < windows; window++ {
		start := float64(window) * ocrWindowSeconds
		if start >= duration {
			break
		}
		length := math.Min(ocrWindowSeconds, duration-start)
		dir := filepath.Join(workRoot, fmt.Sprintf("w%06d", window))
		paths, err := extractOCRFrameWindow(ctx, input, dir, start, length, fps)
		if err != nil {
			if logf != nil {
				logf("runner", "OCR 抽帧失败: "+err.Error(), 1)
			}
			return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeWorkerExited), Message: "ocr frame extraction failed", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
		}
		for offset := 0; offset < len(paths); {
			// 首次推理包含图捕获/预热，单独发 1 帧，避免 8 帧首批在网关
			// 非门控 30s 超时边界附近被截断；预热后的批次仍按 8 帧并发。
			batchSize := ocrBatchSize
			if !warmedUp {
				batchSize = 1
			}
			if logf != nil && window == 0 && offset == 0 {
				logf("runner", "OCR 首批识别中（首次调用可能正在加载模型）", 1)
			}
			end := offset + batchSize
			if end > len(paths) {
				end = len(paths)
			}
			batch := make([]OCRFrame, 0, end-offset)
			for i := offset; i < end; i++ {
				batch = append(batch, OCRFrame{
					ID:   fmt.Sprintf("w%d-f%d", window, i),
					Path: paths[i],
				})
			}
			images, err := e.ocrFrameImages(ctx, adapter, batch)
			if err != nil {
				var callErr *CallError
				if errors.As(err, &callErr) && callErr.Code == domain.ErrorCode(domain.ExecCodeGatewayTimeout) {
					// 网关超时后上游 worker 可能仍在读取抽帧目录；此时保留目录，
					// 避免删除正在处理的输入导致 worker 连锁失败和额外占用 GPU。
					cleanupFrames = false
				} else {
					_ = os.RemoveAll(dir)
				}
				return execadapter.Result{Error: ocrExecFailure(err), Binding: binding, OutputDir: req.OutputDir}
			}
			warmedUp = true
			for i := 0; i < len(batch); i++ {
				image := images[batch[i].ID]
				scaleX, scaleY := 1.0, 1.0
				if image.Width > 0 && image.Height > 0 && meta.Width > 0 && meta.Height > 0 {
					scaleX = float64(meta.Width) / float64(image.Width)
					scaleY = float64(meta.Height) / float64(image.Height)
				}
				at := start + float64(offset+i)/fps
				text, boxes := filteredOCRFrame(image.Lines, scaleX, scaleY, meta.Width, meta.Height)
				builder.add(at, text, boxes)
				framesSeen++
			}
			offset = end
		}
		_ = os.RemoveAll(dir)
		if progress != nil {
			progress("ocr", window+1, windows)
		}
		if logf != nil && (window == 0 || (window+1)%10 == 0 || window+1 == windows) {
			logf("runner", fmt.Sprintf("OCR 已处理 %d/%d 段，共 %d 帧", window+1, windows, framesSeen), 1)
		}
	}
	builder.finish()
	if len(builder.cues) == 0 {
		if extractModeOf(req.Params) == string(domain.ExtractModeASROCR) && extractRequiresPositions(req.Params) {
			// OCR 成功完成且确认画面无字幕：全流程需要 positions 时写入空位置标记，
			// 由 ASR 产出正文，Core 据此跳过 05 擦除并继续后续节点；这与 OCR 失败/超时
			// 必须失败有本质区别。
			outputs, err := writeEmptyOCRPositions(req.OutputDir, meta)
			if err != nil {
				return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeWorkerExited), Message: "write empty ocr positions failed", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
			}
			if progress != nil {
				progress("ocr", windows, windows)
			}
			if logf != nil {
				logf("runner", fmt.Sprintf("OCR 未检测到字幕：写入空位置标记（%d 帧已检查），由 ASR 产出正文", framesSeen), 1)
			}
			return execadapter.Result{Binding: binding, OutputDir: req.OutputDir, Outputs: outputs}
		}
		return execadapter.Result{Error: &execadapter.ExecError{Code: domain.ExecCodeOCRNoSubtitles, Message: "ocr produced no subtitle cues", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	srt := renderOCRSRT(builder.cues)
	if err := writeOutput(req.OutputDir, ocrOutputName, srt); err != nil {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeWorkerExited), Message: "write ocr srt failed", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	outputs := []execadapter.Output{{RelPath: ocrOutputName, SizeBytes: int64(len(srt))}}
	if positions, summary, ok := buildOCRPositions(builder.cues, meta); ok {
		positionsJSON, err := json.MarshalIndent(positions, "", "  ")
		if err != nil {
			return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeWorkerExited), Message: "encode ocr positions failed", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
		}
		summaryJSON, err := json.MarshalIndent(summary, "", "  ")
		if err != nil {
			return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeWorkerExited), Message: "encode ocr positions failed", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
		}
		if err := writeOutput(req.OutputDir, ocrPositionsName, string(positionsJSON)); err != nil {
			return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeWorkerExited), Message: "write ocr positions failed", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
		}
		if err := writeOutput(req.OutputDir, ocrSubtitlePositionsName, string(summaryJSON)); err != nil {
			return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeWorkerExited), Message: "write ocr positions failed", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
		}
		outputs = append(outputs,
			execadapter.Output{RelPath: ocrPositionsName, SizeBytes: int64(len(positionsJSON))},
			execadapter.Output{RelPath: ocrSubtitlePositionsName, SizeBytes: int64(len(summaryJSON))},
		)
	}
	if progress != nil {
		progress("ocr", windows, windows)
	}
	if logf != nil {
		logf("runner", fmt.Sprintf("OCR 完成：%d 条字幕，%d 帧", len(builder.cues), framesSeen), 1)
	}
	return execadapter.Result{
		Binding:   binding,
		OutputDir: req.OutputDir,
		Outputs:   outputs,
	}
}

// writeEmptyOCRPositions 写入空位置文档（合法 JSON 数组 + 零检测摘要）。
func writeEmptyOCRPositions(outputDir string, meta ocrVideoMeta) ([]execadapter.Output, error) {
	positions, summary := emptyOCRPositions(meta)
	positionsJSON, err := json.MarshalIndent(positions, "", "  ")
	if err != nil {
		return nil, err
	}
	summaryJSON, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeOutput(outputDir, ocrPositionsName, string(positionsJSON)); err != nil {
		return nil, err
	}
	if err := writeOutput(outputDir, ocrSubtitlePositionsName, string(summaryJSON)); err != nil {
		return nil, err
	}
	return []execadapter.Output{
		{RelPath: ocrPositionsName, SizeBytes: int64(len(positionsJSON))},
		{RelPath: ocrSubtitlePositionsName, SizeBytes: int64(len(summaryJSON))},
	}, nil
}

// ocrFrameImages 优先走批量端点；服务不支持批量时退化为逐帧 /v1/ocr。
func (e *Executor) ocrFrameImages(ctx context.Context, adapter modeladapter.Adapter, frames []OCRFrame) (map[string]OCRImage, error) {
	images, err := e.client.OCRBatch(ctx, adapter, frames)
	if err != nil && e.recovery != nil && modelStartFailure(err) {
		if recoveryErr := e.recovery(ctx, "ocr", adapter.ModelID); recoveryErr == nil {
			images, err = e.client.OCRBatch(ctx, adapter, frames)
		}
	}
	if err == nil {
		return images, nil
	}
	if !errors.Is(err, errOCRBatchUnsupported) {
		return nil, err
	}
	out := make(map[string]OCRImage, len(frames))
	for _, frame := range frames {
		single, callErr := e.client.OCR(ctx, adapter, frame.Path)
		if callErr != nil {
			return nil, callErr
		}
		if len(single.Images) > 0 {
			out[frame.ID] = single.Images[0]
		} else {
			out[frame.ID] = OCRImage{}
		}
	}
	return out, nil
}

func ocrExecFailure(err error) *execadapter.ExecError {
	var callErr *CallError
	if errors.As(err, &callErr) {
		return callFailure(err)
	}
	return &execadapter.ExecError{
		Code: string(domain.ErrorCodeWorkerExited), Message: "ocr pipeline failed", Retryable: false,
	}
}

// ocrSampleFPS 按提取精度决定抽帧频率：fine 2fps、standard 1fps。
func ocrSampleFPS(params map[string]any) float64 {
	quality := ""
	if raw, ok := params["extract"].(map[string]any); ok {
		quality, _ = raw["ocr_quality"].(string)
	}
	if quality == string(domain.OCRQualityStandard) {
		return 1
	}
	return 2
}

func probeOCRVideo(ctx context.Context, input string) (ocrVideoMeta, error) {
	ffprobe, err := ocrToolPath("FFPROBE_BIN", "ffprobe")
	if err != nil {
		return ocrVideoMeta{}, err
	}
	cmd := exec.CommandContext(ctx, ffprobe,
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "stream=width,height,avg_frame_rate,r_frame_rate:format=duration",
		"-of", "json",
		input,
	)
	out, err := cmd.Output()
	if err != nil {
		return ocrVideoMeta{}, fmt.Errorf("ffprobe: %w", err)
	}
	var info struct {
		Streams []struct {
			Width        int    `json:"width"`
			Height       int    `json:"height"`
			AvgFrameRate string `json:"avg_frame_rate"`
			RFrameRate   string `json:"r_frame_rate"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return ocrVideoMeta{}, fmt.Errorf("ffprobe: decode metadata: %w", err)
	}
	duration, err := strconv.ParseFloat(strings.TrimSpace(info.Format.Duration), 64)
	if err != nil || duration <= 0 {
		return ocrVideoMeta{}, fmt.Errorf("ffprobe: invalid duration")
	}
	if len(info.Streams) == 0 {
		return ocrVideoMeta{}, fmt.Errorf("ffprobe: no video stream")
	}
	stream := info.Streams[0]
	fps := parseFrameRate(stream.AvgFrameRate)
	if fps <= 0 {
		fps = parseFrameRate(stream.RFrameRate)
	}
	if fps <= 0 {
		fps = 25
	}
	return ocrVideoMeta{Duration: duration, FPS: fps, Width: stream.Width, Height: stream.Height}, nil
}

// parseFrameRate 解析 ffprobe 的 "30000/1001" 形式；无效返回 0。
func parseFrameRate(value string) float64 {
	value = strings.TrimSpace(value)
	if value == "" || value == "0/0" {
		return 0
	}
	parts := strings.SplitN(value, "/", 2)
	numerator, err := strconv.ParseFloat(parts[0], 64)
	if err != nil || numerator <= 0 {
		return 0
	}
	denominator := 1.0
	if len(parts) == 2 {
		denominator, err = strconv.ParseFloat(parts[1], 64)
		if err != nil || denominator <= 0 {
			return 0
		}
	}
	return numerator / denominator
}

func extractOCRFrameWindow(ctx context.Context, input, dir string, start, length, fps float64) ([]string, error) {
	ffmpeg, err := ocrToolPath("FFMPEG_BIN", "ffmpeg")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	filter := fmt.Sprintf("fps=%.6g,scale=w='min(1280,iw)':h=-2", fps)
	cmd := exec.CommandContext(ctx, ffmpeg,
		"-hide_banner", "-loglevel", "error", "-nostdin", "-y",
		"-ss", strconv.FormatFloat(start, 'f', 3, 64),
		"-t", strconv.FormatFloat(length, 'f', 3, 64),
		"-i", input,
		"-vf", filter,
		"-start_number", "0",
		filepath.Join(dir, "frame-%06d.png"),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("ffmpeg: %w (%s)", err, firstLine(string(out)))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".png") {
			continue
		}
		paths = append(paths, filepath.Join(dir, entry.Name()))
	}
	sort.Strings(paths)
	return paths, nil
}

func ocrToolPath(envKey, name string) (string, error) {
	if path := strings.TrimSpace(os.Getenv(envKey)); path != "" {
		return path, nil
	}
	path, err := exec.LookPath(name)
	if err != nil || path == "" {
		return "", fmt.Errorf("%s unavailable", name)
	}
	return path, nil
}

func firstLine(text string) string {
	if index := strings.IndexByte(text, '\n'); index >= 0 {
		text = text[:index]
	}
	if len(text) > 512 {
		text = text[:512]
	}
	return strings.TrimSpace(text)
}
