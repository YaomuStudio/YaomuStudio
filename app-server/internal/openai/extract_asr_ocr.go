package openai

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/execadapter"
)

// 04 提取的 asr_ocr（ASR+OCR 智能校正）实现：
//  1. 先跑 OCR：产出字幕文本 + 字幕区域位置（05 擦除需要位置）。
//  2. 再跑 ASR：产出语音转写。
//  3. 用 OCR 字幕行校正 ASR：时间重叠足够的 ASR 句采用 OCR 的文本与时间戳
//     （OCR 是画面上真实字幕，作为校验/时间戳修正基准），无字幕覆盖的语音保留 ASR。
//
// OCR 失败时回退 ASR；ASR 失败时回退 OCR（已有落盘字幕）。

// extractModeOf 读取 04 任务的提取模式（缺省 asr）。
func extractModeOf(params map[string]any) string {
	if raw, ok := params["extract"].(map[string]any); ok {
		if mode, ok := raw["mode"].(string); ok && mode != "" {
			return mode
		}
	}
	return string(domain.ExtractModeASR)
}

// executeExtractASROCR 执行「ASR+OCR 智能校正」提取。
func (e *Executor) executeExtractASROCR(ctx context.Context, req execadapter.Request, binding execadapter.Binding, progress execadapter.ProgressFunc, logf execadapter.LogFunc) execadapter.Result {
	// 1. OCR：写 source.srt（OCR 文本）与 positions，供擦除定位。
	ocrRes := e.executeOCR(ctx, req, binding, nil, logf)
	ocrOK := ocrRes.Error == nil && ocrRes.TransportErr == nil
	var ocrSrt string
	if ocrOK {
		if data, err := os.ReadFile(filepath.Join(req.OutputDir, asrOutputName)); err == nil {
			ocrSrt = string(data)
		}
	}

	// 2. ASR：从同一媒体抽取音频转写。
	asrSrt, asrErr := e.transcribe(ctx, req, logf)
	if asrErr != nil {
		if ocrOK {
			// OCR 字幕已在盘上；回退 OCR 结果，保证擦除/后续链路可推进。
			if logf != nil {
				logf("runner", "ASR 失败，回退 OCR 字幕", 1)
			}
			if progress != nil {
				progress("asr_ocr", 1, 1)
			}
			return ocrRes
		}
		return execadapter.Result{Error: asrErr, Binding: binding, OutputDir: req.OutputDir}
	}
	if !ocrOK {
		if err := writeOutput(req.OutputDir, asrOutputName, asrSrt); err != nil {
			return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeWorkerExited), Message: "write asr srt failed", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
		}
		if progress != nil {
			progress("asr_ocr", 1, 1)
		}
		return execadapter.Result{Binding: binding, OutputDir: req.OutputDir, Outputs: []execadapter.Output{{RelPath: asrOutputName, SizeBytes: int64(len(asrSrt))}}}
	}

	// 3. 合并校正：OCR 校正 ASR 文本与时间戳。
	merged := mergeASRSRTWithOCR(asrSrt, ocrSrt)
	if err := writeOutput(req.OutputDir, asrOutputName, merged); err != nil {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeWorkerExited), Message: "write asr srt failed", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	outputs := ocrRes.Outputs
	for i := range outputs {
		if outputs[i].RelPath == asrOutputName {
			outputs[i].SizeBytes = int64(len(merged))
		}
	}
	if logf != nil {
		logf("runner", fmt.Sprintf("ASR+OCR 校正完成：ASR %d 行 / OCR %d 行", len(parseSRTCues(asrSrt)), len(parseSRTCues(ocrSrt))), 1)
	}
	if progress != nil {
		progress("asr_ocr", 1, 1)
	}
	return execadapter.Result{Binding: binding, OutputDir: req.OutputDir, Outputs: outputs}
}

// mergeASRSRTWithOCR 用 OCR 字幕行校正 ASR 转写。
//
// 对每条 ASR 句，找时间重叠最多的未用 OCR 行；重叠占 ASR 时长 ≥50% 时采用 OCR 的
// 文本与起止时间（文本 + 时间戳修正），否则保留 ASR。未被任何 ASR 句命中的 OCR 行
// （画面上有字幕但没识别到对应语音）也保留，最后按时间排序并修正重叠。
func mergeASRSRTWithOCR(asrSrt, ocrSrt string) string {
	asr := parseSRTCues(asrSrt)
	ocr := parseSRTCues(ocrSrt)
	if len(ocr) == 0 {
		return asrSrt
	}
	if len(asr) == 0 {
		return ocrSrt
	}
	used := make([]bool, len(ocr))
	out := make([]subtitleCue, 0, len(asr)+len(ocr))
	for _, a := range asr {
		asrDur := a.end - a.start
		var idxs []int
		totalOverlap := 0.0
		for i, o := range ocr {
			if used[i] {
				continue
			}
			if ov := cueOverlap(a, o); ov > 0 {
				idxs = append(idxs, i)
				totalOverlap += ov
			}
		}
		// ASR 一句常覆盖多行字幕：用其覆盖的全部 OCR 行（各自文本+时间戳）替换，
		// 而不是只取一条，避免剩余 OCR 行被挤成 1ms 碎窗。
		if asrDur > 0 && len(idxs) > 0 && totalOverlap/asrDur >= 0.5 {
			sort.SliceStable(idxs, func(x, y int) bool { return ocr[idxs[x]].start < ocr[idxs[y]].start })
			for _, i := range idxs {
				used[i] = true
				out = append(out, ocr[i])
			}
			continue
		}
		out = append(out, a)
	}
	for i, o := range ocr {
		if !used[i] {
			out = append(out, o)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].start < out[j].start })
	return renderSRT(fixCues(out))
}

// cueOverlap 返回两条字幕的时间重叠秒数。
func cueOverlap(a, b subtitleCue) float64 {
	start := a.start
	if b.start > start {
		start = b.start
	}
	end := a.end
	if b.end < end {
		end = b.end
	}
	if end <= start {
		return 0
	}
	return end - start
}

// parseSRTCues 解析 SRT 文本为字幕句（秒）。宽松解析：跳过无法识别的块。
func parseSRTCues(srt string) []subtitleCue {
	normalized := strings.ReplaceAll(srt, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	var cues []subtitleCue
	for _, block := range strings.Split(strings.TrimSpace(normalized), "\n\n") {
		lines := strings.Split(strings.TrimSpace(block), "\n")
		if len(lines) < 2 {
			continue
		}
		timeIdx := -1
		for i, line := range lines {
			if strings.Contains(line, "-->") {
				timeIdx = i
				break
			}
		}
		if timeIdx < 0 || timeIdx+1 >= len(lines) {
			continue
		}
		parts := strings.Split(lines[timeIdx], "-->")
		if len(parts) != 2 {
			continue
		}
		start, okStart := parseSRTTime(parts[0])
		end, okEnd := parseSRTTime(parts[1])
		if !okStart || !okEnd || end <= start {
			continue
		}
		text := strings.TrimSpace(strings.Join(lines[timeIdx+1:], " "))
		if text == "" {
			continue
		}
		cues = append(cues, subtitleCue{start: start, end: end, text: text})
	}
	return cues
}

// parseSRTTime 解析 "HH:MM:SS,mmm" 或 "HH:MM:SS.mmm" 为秒。
func parseSRTTime(value string) (float64, bool) {
	token := strings.TrimSpace(value)
	// 去掉可能存在的坐标/样式后缀，仅保留时间部分。
	if idx := strings.IndexAny(token, " \t"); idx >= 0 {
		token = token[:idx]
	}
	token = strings.ReplaceAll(token, ",", ".")
	parts := strings.Split(token, ":")
	if len(parts) != 3 {
		return 0, false
	}
	hours, errH := strconv.Atoi(parts[0])
	if errH != nil {
		return 0, false
	}
	minutes, errM := strconv.Atoi(parts[1])
	if errM != nil {
		return 0, false
	}
	seconds, errS := strconv.ParseFloat(parts[2], 64)
	if errS != nil {
		return 0, false
	}
	total := float64(hours*3600+minutes*60) + seconds
	if total < 0 {
		return 0, false
	}
	return total, true
}
