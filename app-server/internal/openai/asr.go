package openai

import (
	"context"
	"fmt"
	"math"
	"strings"
	"unicode"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

// 本文件把 OpenAI `/v1/audio/transcriptions` 的 verbose_json 结果合成为
// Core 04 节点要求的唯一 ``source.srt``。逻辑移植自
// runner/src/yaomustudio_runner/asr_srt.py（纯数据转换，不依赖 FlashCLI CLI）。

const (
	defaultMaxWordGapMS = 2000.0
	defaultMaxLineWidth = 80
)

type asrWord struct {
	text  string
	start float64
	end   float64
}

type subtitleCue struct {
	start float64
	end   float64
	text  string
}

// TranscribeSRT 调用 ASR 转写并把 verbose_json 合成为 SRT 文本。
//
// audioPath 是待转写音频的本地路径；language 为 ISO-639-1（可为空）。
func (c *Client) TranscribeSRT(ctx context.Context, adapter modeladapter.Adapter, audioPath, language string) (string, error) {
	in := Input{Files: map[string]string{"file": audioPath}}
	if language != "" {
		in.Values = map[string]string{"language": language}
	}
	result, err := c.Invoke(ctx, adapter, in)
	if err != nil {
		return "", err
	}
	return srtFromTranscription(result.Object)
}

// srtFromTranscription 从 verbose_json 提取的 fields（text/words）合成 SRT。
func srtFromTranscription(fields map[string]any) (string, error) {
	text, _ := fields["text"].(string)
	words, err := normalizeWords(fields["words"])
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(text) == "" && len(words) == 0 {
		return "", fmt.Errorf("openai: asr result empty")
	}
	if len(words) == 0 {
		return "", fmt.Errorf("openai: asr result missing word timestamps")
	}
	return renderSRT(buildCues(text, words)), nil
}

// normalizeWords 解析 OpenAI verbose_json.words（{"word","start","end"}）。
func normalizeWords(raw any) ([]asrWord, error) {
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("openai: asr words not an array")
	}
	words := make([]asrWord, 0, len(items))
	for _, item := range items {
		record, ok := item.(map[string]any)
		if !ok {
			continue
		}
		text, _ := record["word"].(string)
		if text == "" {
			continue
		}
		start, hasStart := finiteNumber(record["start"])
		if !hasStart {
			continue
		}
		end, hasEnd := finiteNumber(record["end"])
		if !hasEnd {
			end = start
		}
		if start < 0 {
			start = 0
		}
		if end < start {
			end = start
		}
		words = append(words, asrWord{text: text, start: start, end: end})
	}
	return words, nil
}

func finiteNumber(value any) (float64, bool) {
	var number float64
	switch v := value.(type) {
	case float64:
		number = v
	case int:
		number = float64(v)
	case int64:
		number = float64(v)
	default:
		return 0, false
	}
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}

func displayWidth(r rune) int {
	if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
		return 2
	}
	if (r >= 0xFF01 && r <= 0xFF60) || (r >= 0xFFE0 && r <= 0xFFE6) {
		return 2
	}
	return 1
}

func wordDisplayWidth(text string) int {
	width := 0
	for _, r := range text {
		if isAlnum(r) {
			width += displayWidth(r)
		}
	}
	return width
}

func isAlnum(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func joinText(left, right string) string {
	if left == "" {
		return right
	}
	if right == "" {
		return left
	}
	lr := []rune(left)
	rr := []rune(right)
	if isASCIIAlnum(lr[len(lr)-1]) && isASCIIAlnum(rr[0]) {
		return left + " " + right
	}
	return left + right
}

func isASCIIAlnum(r rune) bool { return r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)) }

func joinWords(words []asrWord) string {
	text := ""
	for _, word := range words {
		text = joinText(text, word.text)
	}
	return text
}

// buildCues 把全文与词时间戳合成为字幕块（对齐不足时退回按词分组）。
func buildCues(text string, words []asrWord) []subtitleCue {
	if len(words) == 0 {
		return nil
	}
	fullText := strings.Join(strings.Fields(text), " ")
	if fullText != "" {
		cues := splitWithText(fullText, words, defaultMaxWordGapMS, defaultMaxLineWidth)
		return fixCues(cues)
	}
	return fixCues(splitByWords(words, defaultMaxWordGapMS, defaultMaxLineWidth))
}

func splitByWords(words []asrWord, maxGapMS, maxWidth float64) []subtitleCue {
	var cues []subtitleCue
	var group []asrWord
	width := 0
	flush := func() {
		if len(group) == 0 {
			return
		}
		text := joinWords(group)
		if strings.TrimSpace(text) != "" {
			start := group[0].start
			end := group[0].end
			for _, w := range group {
				if w.start < start {
					start = w.start
				}
				if w.end > end {
					end = w.end
				}
			}
			cues = append(cues, subtitleCue{start: start, end: end, text: text})
		}
		group = nil
		width = 0
	}
	for _, word := range words {
		wordWidth := wordDisplayWidth(word.text)
		if len(group) > 0 {
			gapMS := (word.start - group[len(group)-1].end) * 1000.0
			if gapMS > maxGapMS || (width > 0 && float64(width)+float64(wordWidth) > maxWidth) {
				flush()
			}
		}
		group = append(group, word)
		width += wordWidth
	}
	flush()
	return cues
}

// splitWithText 优先用带标点全文对齐词时间戳切块。
func splitWithText(fullText string, words []asrWord, maxGapMS, maxWidth float64) []subtitleCue {
	runes := []rune(fullText)
	mapping, totalAlnum := charToWordMapping(runes, words)
	if totalAlnum == 0 || float64(len(mapping))/float64(totalAlnum) < 0.8 {
		return splitByWords(words, maxGapMS, maxWidth)
	}

	var cues []subtitleCue
	segmentStart := 0
	currentStart := -1
	currentEnd := -1
	lastWord := -1
	cueStart := -1.0
	cueEnd := 0.0
	lineWidth := 0

	emit := func(endChar int) {
		if currentStart < 0 || currentEnd < 0 || cueStart < 0 {
			return
		}
		text := strings.TrimSpace(string(runes[segmentStart:endChar]))
		if text != "" {
			cues = append(cues, subtitleCue{start: cueStart, end: cueEnd, text: text})
		}
		segmentStart = endChar
		currentStart = -1
		currentEnd = -1
		lastWord = -1
		cueStart = -1.0
		cueEnd = 0.0
		lineWidth = 0
	}

	for charIndex, r := range runes {
		wordIndex := -1
		if isAlnum(r) {
			if mapped, ok := mapping[charIndex]; ok {
				wordIndex = mapped
			}
		}
		if wordIndex >= 0 {
			if wordIndex != lastWord && currentStart >= 0 {
				forceBreak := false
				if lastWord >= 0 {
					gapMS := (words[wordIndex].start - words[lastWord].end) * 1000.0
					if gapMS > maxGapMS {
						forceBreak = true
					}
				}
				if !forceBreak && lineWidth > 0 {
					nextWidth := wordDisplayWidth(words[wordIndex].text)
					if float64(lineWidth)+float64(nextWidth) > maxWidth {
						forceBreak = true
					}
				}
				if forceBreak {
					emit(charIndex)
				}
			}
			if currentStart < 0 {
				currentStart = wordIndex
			}
			if cueStart < 0 {
				cueStart = words[wordIndex].start
			} else if words[wordIndex].start < cueStart {
				cueStart = words[wordIndex].start
			}
			if words[wordIndex].end > cueEnd {
				cueEnd = words[wordIndex].end
			}
			currentEnd = wordIndex
			lastWord = wordIndex
			lineWidth += displayWidth(r)
		} else {
			lineWidth += displayWidth(r)
			if strings.ContainsRune(breakPunctuations, r) && currentStart >= 0 {
				emit(charIndex + 1)
			}
		}
	}
	emit(len(runes))
	return cues
}

var breakPunctuations = "。！？；.!?;，,"

// charToWordMapping 把全文的字母/数字字符按顺序映射到词索引。
func charToWordMapping(runes []rune, words []asrWord) (map[int]int, int) {
	wordChars := make([]int, 0)
	for wordIndex, word := range words {
		for _, r := range word.text {
			if isAlnum(r) {
				wordChars = append(wordChars, wordIndex)
			}
		}
	}
	mapping := map[int]int{}
	cursor := 0
	totalAlnum := 0
	for charIndex, r := range runes {
		if !isAlnum(r) {
			continue
		}
		totalAlnum++
		if cursor < len(wordChars) {
			mapping[charIndex] = wordChars[cursor]
			cursor++
		}
	}
	return mapping, totalAlnum
}

func isFinite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

func toMS(seconds float64) int {
	if !isFinite(seconds) {
		return 0
	}
	ms := int(math.Round(math.Max(0.0, seconds) * 1000.0))
	if ms < 0 {
		return 0
	}
	return ms
}

func fixCues(cues []subtitleCue) []subtitleCue {
	var fixed []subtitleCue
	for _, cue := range cues {
		text := strings.Join(strings.Fields(cue.text), " ")
		if text == "" {
			continue
		}
		startMS := toMS(cue.start)
		endMS := toMS(cue.end)
		if endMS < startMS+1 {
			endMS = startMS + 1
		}
		if len(fixed) > 0 {
			prev := fixed[len(fixed)-1]
			prevStartMS := toMS(prev.start)
			prevEndMS := toMS(prev.end)
			if startMS < prevEndMS {
				if startMS > prevStartMS {
					newPrevEnd := startMS
					if newPrevEnd < prevStartMS+1 {
						newPrevEnd = prevStartMS + 1
					}
					fixed[len(fixed)-1].end = float64(newPrevEnd) / 1000.0
					if startMS < newPrevEnd {
						startMS = newPrevEnd
						if endMS < startMS+1 {
							endMS = startMS + 1
						}
					}
				} else {
					startMS = prevEndMS
					if endMS < startMS+1 {
						endMS = startMS + 1
					}
				}
			}
		}
		fixed = append(fixed, subtitleCue{start: float64(startMS) / 1000.0, end: float64(endMS) / 1000.0, text: text})
	}
	return fixed
}

func formatSRTTime(seconds float64) string {
	if !isFinite(seconds) {
		seconds = 0
	}
	totalMS := int(math.Round(math.Max(0.0, seconds) * 1000.0))
	hours := totalMS / (3600 * 1000)
	remainder := totalMS % (3600 * 1000)
	minutes := remainder / (60 * 1000)
	remainder %= 60 * 1000
	secs := remainder / 1000
	millis := remainder % 1000
	return fmt.Sprintf("%02d:%02d:%02d,%03d", hours, minutes, secs, millis)
}

func renderSRT(cues []subtitleCue) string {
	if len(cues) == 0 {
		return ""
	}
	blocks := make([]string, 0, len(cues))
	for index, cue := range cues {
		blocks = append(blocks, fmt.Sprintf("%d\n%s --> %s\n%s", index+1, formatSRTTime(cue.start), formatSRTTime(cue.end), cue.text))
	}
	return strings.Join(blocks, "\n\n") + "\n"
}
