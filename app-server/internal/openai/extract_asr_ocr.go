package openai

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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
// OCR 失败时仅在不需要 positions 且不是网关超时的情况下回退 ASR；
// ASR 失败时回退 OCR（已有落盘字幕与 positions）。

// extractModeOf 读取 04 任务的提取模式（缺省 asr）。
func extractModeOf(params map[string]any) string {
	if raw, ok := params["extract"].(map[string]any); ok {
		if mode, ok := raw["mode"].(string); ok && mode != "" {
			return mode
		}
	}
	return string(domain.ExtractModeASR)
}

// extractRequiresPositions 报告 04 是否必须产出 OCR 字幕位置（模板含 05 擦除）。
func extractRequiresPositions(params map[string]any) bool {
	raw, ok := params["extract"].(map[string]any)
	if !ok {
		return false
	}
	required, _ := raw["require_positions"].(bool)
	return required
}

// asrocrReturnOCRFailure 决定 OCR 失败时是直接让 04 失败，还是允许降级为 ASR。
// “OCR 正常完成但无字幕”是合法空结果，可继续 ASR；真实 OCR 错误、传输中断或
// 网关超时在需要 positions 时必须失败，避免把模型故障静默降级为 ASR。
func asrocrReturnOCRFailure(ocrRes execadapter.Result, requirePositions bool) bool {
	if ocrRes.Error == nil && ocrRes.TransportErr == nil {
		return false
	}
	if ocrRes.TransportErr != nil {
		return true
	}
	if ocrRes.Error != nil && ocrRes.Error.Code == domain.ExecCodeOCRNoSubtitles {
		return false
	}
	if requirePositions {
		return true
	}
	return ocrRes.Error != nil && ocrRes.Error.Code == domain.ExecCodeGatewayTimeout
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
	if !ocrOK && asrocrReturnOCRFailure(ocrRes, extractRequiresPositions(req.Params)) {
		// 05 擦除必须有 OCR positions；网关超时后上游 worker 可能仍在处理且占用 GPU，
		// 此时不能静默降级为 ASR 并立刻发起下一次模型请求。直接保留 04 失败，
		// 让错误停在提取环节，用户重试 04 即可在网关恢复后重新产出 positions。
		if logf != nil {
			logf("runner", "OCR 失败且需要字幕位置/网关超时，停止 ASR+OCR 降级", 1)
		}
		if ocrRes.Error == nil {
			ocrRes.Error = &execadapter.ExecError{
				Code: string(domain.ErrorCodeWorkerExited), Message: "ocr failed", Retryable: true,
			}
		}
		return execadapter.Result{Error: ocrRes.Error, TransportErr: ocrRes.TransportErr, Binding: binding, OutputDir: req.OutputDir}
	}

	// 2. ASR：从同一媒体抽取音频转写。
	asrSrt, asrErr := e.transcribe(ctx, req, logf)
	if asrErr != nil {
		if ocrOK && strings.TrimSpace(ocrSrt) != "" {
			// OCR 字幕已在盘上；回退 OCR 结果，保证擦除/后续链路可推进。
			if logf != nil {
				logf("runner", "ASR 失败，回退 OCR 字幕", 1)
			}
			if progress != nil {
				progress("asr_ocr", 1, 1)
			}
			return ocrRes
		}
		// OCR 无字幕（或未成功）时不能回退到没有正文的 OCR 结果，保留 ASR 错误。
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

	// 3. 合并校正：OCR 提供分段/时间戳/位置，ASR 校正文本（先 OCR 提取再用 ASR 校正）。
	// OCR 确认无字幕时 ocrSrt 为空，mergeOCRWithASR 会直接返回 ASR 正文，同时保留
	// 04 写入的空 positions 标记供 Core 跳过 05 擦除。
	merged := mergeOCRWithASR(ocrSrt, asrSrt)
	if err := writeOutput(req.OutputDir, asrOutputName, merged); err != nil {
		return execadapter.Result{Error: &execadapter.ExecError{Code: string(domain.ErrorCodeWorkerExited), Message: "write asr srt failed", Retryable: false}, Binding: binding, OutputDir: req.OutputDir}
	}
	outputs := ocrRes.Outputs
	foundASROutput := false
	for i := range outputs {
		if outputs[i].RelPath == asrOutputName {
			outputs[i].SizeBytes = int64(len(merged))
			foundASROutput = true
		}
	}
	if !foundASROutput {
		outputs = append(outputs, execadapter.Output{RelPath: asrOutputName, SizeBytes: int64(len(merged))})
	}
	if logf != nil {
		logf("runner", fmt.Sprintf("ASR+OCR 校正完成：ASR %d 行 / OCR %d 行", len(parseSRTCues(asrSrt)), len(parseSRTCues(ocrSrt))), 1)
	}
	if progress != nil {
		progress("asr_ocr", 1, 1)
	}
	return execadapter.Result{Binding: binding, OutputDir: req.OutputDir, Outputs: outputs}
}

// mergeOCRWithASR 按文档「先 OCR 提取、再用 ASR 校正」合并：
//
//   - OCR 提供字幕分段、起止时间戳（以及 05 擦除用的位置，由调用方另存）。
//   - ASR 提供语音转写，用来校正 OCR 行的文本：每条 ASR 句只校正与其时间重叠最大、
//     且重叠占该 OCR 行时长 ≥50% 的那一行，避免同一句 ASR 文本重复落到多行。
//   - 没有 ASR 覆盖的 OCR 行保留 OCR 原文（例如纯画面文字）。
//
// OCR 为空回退 ASR；ASR 为空回退 OCR。注：逐字校正需要词级强制对齐，当前用句级
// 时间重叠做保守校正，不会用低置信 ASR 覆盖整行。
func mergeOCRWithASR(ocrSrt, asrSrt string) string {
	ocr := parseSRTCues(ocrSrt)
	asr := parseSRTCues(asrSrt)
	if len(ocr) == 0 {
		return asrSrt
	}
	if len(asr) == 0 {
		return ocrSrt
	}
	corrected := make([]string, len(ocr))
	for i := range corrected {
		corrected[i] = ocr[i].text
	}
	// 预计算每条 ASR 句覆盖了多少条 OCR 行：ASR 整段往往是一条长句，
	// 若把它塞进第一条 OCR 行，会把后面 OCR 行的内容重复到第一行。
	asrCoverCount := make([]int, len(asr))
	for _, o := range ocr {
		ocrDur := o.end - o.start
		if ocrDur <= 0 {
			continue
		}
		for ai, a := range asr {
			if cueOverlap(o, a)/ocrDur >= 0.8 {
				asrCoverCount[ai]++
			}
		}
	}
	used := make([]bool, len(asr))
	for oi, o := range ocr {
		ocrDur := o.end - o.start
		best := -1
		bestOverlap := 0.0
		for ai, a := range asr {
			if used[ai] {
				continue
			}
			if ov := cueOverlap(o, a); ov > bestOverlap {
				bestOverlap = ov
				best = ai
			}
		}
		if best < 0 || ocrDur <= 0 || bestOverlap/ocrDur < 0.8 {
			continue
		}
		// 只接受 1:1 对齐：ASR 句不能同时覆盖多条 OCR 行，且 ASR 句本身也要
		// 基本落在这一行内。否则保留 OCR 原文，避免整段 ASR 文本重复落到首行。
		asrDur := asr[best].end - asr[best].start
		if asrCoverCount[best] != 1 || asrDur <= 0 || bestOverlap/asrDur < 0.8 {
			continue
		}
		used[best] = true
		if text := strings.TrimSpace(asr[best].text); text != "" {
			corrected[oi] = text
		}
	}
	cues := make([]subtitleCue, 0, len(ocr))
	for i, o := range ocr {
		cues = append(cues, subtitleCue{start: o.start, end: o.end, text: corrected[i]})
	}
	return renderSRT(fixCues(cues))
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
