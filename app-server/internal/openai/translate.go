package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

// 本文件实现 06 翻译的 OpenAI 数据链路：源 SRT → JSON 数组 → /v1/chat/completions
// → 模型返回的 JSON 数组 → translated.srt。时间戳统一为毫秒（与 domain.Segment 一致）。

// translateOutputName 是 06 节点产物契约要求的唯一 SRT 文件名。
const translateOutputName = "translated.srt"

type translateSegment struct {
	startMs int64
	endMs   int64
	text    string
}

// promptNames 是译制目标语言 code（ui/src/domain/languages.ts TARGET_LANGUAGES）
// → translate_prompts/<name>.md 的映射。区域变体（pt-br/es-mx/zh-tw）归到基础语言；
// 方言文件以「chinese-<方言名>」命名（如 chinese-粤语.md），code 与文件名一致时透传命中。
// tl/ro/bg/hr 是目标语言但无对应提示词文件，属待补缺口。
var promptNames = map[string]string{
	"en": "english", "ja": "japanese", "ko": "korean",
	"zh": "chinese", "zh-CN": "chinese", "zh-Hans": "chinese", "zh_CN": "chinese",
	"zh-tw": "chinese", "zh-TW": "chinese", "zh-Hant": "chinese", "ru": "russian", "fr": "french",
	"de": "german", "es": "spanish", "es-mx": "spanish", "pt": "portuguese",
	"pt-br": "portuguese", "ar": "arabic", "he": "hebrew", "it": "italian",
	"hi": "hindi", "id": "indonesian", "th": "thai", "tr": "turkish",
	"uk": "ukrainian", "vi": "vietnamese", "cs": "czech", "da": "danish",
	"nl": "dutch", "fi": "finnish", "el": "greek", "hu": "hungarian",
	"ms": "malay", "no": "norwegian", "pl": "polish", "sv": "swedish",
	"sw": "swahili", "kk": "kazakh", "km": "khmer", "uz": "uzbek",
}

// translatePromptName 把目标语言 code 映射到提示词文件名。
//
// 区域变体（en-US / fr-CA / de-AT…）回落到基础语言提示词；中文方言
// （chinese-粤语 等）保留原 code，命中各自方言提示词文件，不会被误判为基础语言。
// 未知 code 返回原文。
func translatePromptName(code string) string {
	if name, ok := promptNames[code]; ok {
		return name
	}
	if !strings.HasPrefix(code, "chinese-") {
		if idx := strings.IndexAny(code, "-_"); idx > 0 {
			if name, ok := promptNames[code[:idx]]; ok {
				return name
			}
		}
	}
	return code
}

// TranslateSRT 读取源 SRT、调用 chat 翻译、合成 translated.srt 文本。
//
// sourceSRTPath 是冻结源字幕的本地路径；language 是目标语言 code。
func (c *Client) TranslateSRT(ctx context.Context, adapter modeladapter.Adapter, sourceSRTPath, language string) (string, error) {
	data, err := os.ReadFile(sourceSRTPath)
	if err != nil {
		return "", fmt.Errorf("openai: read source subtitle: %w", err)
	}
	source, err := parseSourceSRT(data)
	if err != nil {
		return "", err
	}
	promptName := translatePromptName(language)
	// 整段字幕一次性翻译会超出模型的 max_tokens/上下文，返回 finish_reason=length
	// 被截断（JSON 不完整导致解析失败），且单请求耗时极长。按字数/条数分批翻译。
	translated := make([]translateSegment, 0, len(source))
	for _, batch := range chunkSegments(source) {
		parsed, err := c.translateBatch(ctx, adapter, promptName, batch)
		if err != nil {
			return "", err
		}
		translated = append(translated, parsed...)
	}
	return renderTranslatedSRT(translated), nil
}

// translateBatch 翻译一批；若这批仍被截断（解析失败/条数不符），二分重试直到单条，
// 让超长视频或啰嗦语种不会因某批超限而整体失败。网络/服务错误不在此重试。
func (c *Client) translateBatch(ctx context.Context, adapter modeladapter.Adapter, promptName string, batch []translateSegment) ([]translateSegment, error) {
	texts, err := buildTextsJSON(batch)
	if err != nil {
		return nil, err
	}
	result, err := c.Invoke(ctx, adapter, Input{Values: map[string]string{
		"language": promptName,
		"texts":    texts,
	}})
	if err != nil {
		return nil, err
	}
	parsed, err := parseTranslation(result.Text, batch)
	if err == nil {
		return parsed, nil
	}
	if len(batch) <= 1 {
		return nil, err
	}
	mid := len(batch) / 2
	left, err := c.translateBatch(ctx, adapter, promptName, batch[:mid])
	if err != nil {
		return nil, err
	}
	right, err := c.translateBatch(ctx, adapter, promptName, batch[mid:])
	if err != nil {
		return nil, err
	}
	return append(left, right...), nil
}

// 单批翻译的预算：控制源文本字数与条数，保证模型输出在 max_tokens 内不被截断，
// 同时缩短单请求耗时。中文一句约十几字，1000 字约几十句。
const (
	translateChunkMaxChars = 1000
	translateChunkMaxLines = 30
)

// chunkSegments 把字幕按字数与条数预算切成若干批。
func chunkSegments(segments []translateSegment) [][]translateSegment {
	batches := make([][]translateSegment, 0, len(segments)/translateChunkMaxLines+1)
	var cur []translateSegment
	curChars := 0
	for _, s := range segments {
		if len(cur) > 0 && (curChars+len(s.text) > translateChunkMaxChars || len(cur) >= translateChunkMaxLines) {
			batches = append(batches, cur)
			cur = nil
			curChars = 0
		}
		cur = append(cur, s)
		curChars += len(s.text)
	}
	if len(cur) > 0 {
		batches = append(batches, cur)
	}
	return batches
}

func parseSourceSRT(data []byte) ([]translateSegment, error) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	blocks := strings.Split(strings.TrimSpace(text), "\n\n")
	var segments []translateSegment
	for _, block := range blocks {
		lines := strings.Split(block, "\n")
		if len(lines) < 2 {
			continue
		}
		timingLine := lines[1]
		start, end, ok := parseSRTTimingMS(timingLine)
		if !ok {
			continue
		}
		content := strings.Join(lines[2:], "\n")
		if strings.TrimSpace(content) == "" {
			continue
		}
		segments = append(segments, translateSegment{startMs: start, endMs: end, text: content})
	}
	if len(segments) == 0 {
		return nil, fmt.Errorf("openai: source subtitle has no segments")
	}
	return segments, nil
}

var srtTimingRe = regexp.MustCompile(`^(\d{1,2}:\d{2}:\d{2},\d{3})\s*-->\s*(\d{1,2}:\d{2}:\d{2},\d{3})`)

func parseSRTTimingMS(line string) (int64, int64, bool) {
	match := srtTimingRe.FindStringSubmatch(line)
	if match == nil {
		return 0, 0, false
	}
	start, err := parseSRTTimeMS(match[1])
	if err != nil {
		return 0, 0, false
	}
	end, err := parseSRTTimeMS(match[2])
	if err != nil {
		return 0, 0, false
	}
	if end < start {
		end = start + 1
	}
	return start, end, true
}

func parseSRTTimeMS(raw string) (int64, error) {
	parts := strings.SplitN(raw, ":", 3)
	if len(parts) != 3 {
		return 0, fmt.Errorf("invalid srt time %q", raw)
	}
	hours, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, err
	}
	minutes, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return 0, err
	}
	secMillis := parts[2]
	secParts := strings.SplitN(secMillis, ",", 2)
	if len(secParts) != 2 {
		return 0, fmt.Errorf("invalid srt time %q", raw)
	}
	seconds, err := strconv.ParseInt(secParts[0], 10, 64)
	if err != nil {
		return 0, err
	}
	millis, err := strconv.ParseInt(secParts[1], 10, 64)
	if err != nil {
		return 0, err
	}
	return hours*3600_000 + minutes*60_000 + seconds*1000 + millis, nil
}

func buildTextsJSON(segments []translateSegment) (string, error) {
	type item struct {
		Start int64  `json:"start"`
		End   int64  `json:"end"`
		Text  string `json:"text"`
	}
	items := make([]item, 0, len(segments))
	for _, s := range segments {
		items = append(items, item{Start: s.startMs, End: s.endMs, Text: s.text})
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// extractJSONFence 提取 ```json ... ``` 代码块；无围栏时回退整段。
func extractJSONFence(text string) string {
	lower := strings.ToLower(text)
	start := strings.Index(lower, "```json")
	if start < 0 {
		start = strings.Index(lower, "```")
	}
	if start >= 0 {
		start += strings.Index(lower[start:], "\n") + 1
		end := strings.Index(lower[start:], "```")
		if end >= 0 {
			return strings.TrimSpace(text[start : start+end])
		}
	}
	return strings.TrimSpace(text)
}

func parseTranslation(raw string, source []translateSegment) ([]translateSegment, error) {
	fenced := extractJSONFence(raw)
	var items []struct {
		Start int64  `json:"start"`
		End   int64  `json:"end"`
		Text  string `json:"text"`
	}
	if err := json.Unmarshal([]byte(fenced), &items); err != nil {
		return nil, fmt.Errorf("openai: decode translation: %w", err)
	}
	if len(items) != len(source) {
		return nil, fmt.Errorf("openai: translation count %d != source %d", len(items), len(source))
	}
	translated := make([]translateSegment, 0, len(items))
	for i, item := range items {
		text := strings.TrimSpace(item.Text)
		if text == "" {
			return nil, fmt.Errorf("openai: translation entry %d empty", i)
		}
		// 时间戳以源为准（模型被要求不改 start/end）。
		translated = append(translated, translateSegment{startMs: source[i].startMs, endMs: source[i].endMs, text: text})
	}
	return translated, nil
}

func renderTranslatedSRT(segments []translateSegment) string {
	var b strings.Builder
	index := 0
	for _, s := range segments {
		if strings.TrimSpace(s.text) == "" {
			continue
		}
		index++
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", index, srtTimeMS(s.startMs), srtTimeMS(s.endMs), s.text)
	}
	return b.String()
}

func srtTimeMS(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	hours := ms / 3600_000
	ms %= 3600_000
	minutes := ms / 60_000
	ms %= 60_000
	seconds := ms / 1000
	millis := ms % 1000
	return fmt.Sprintf("%02d:%02d:%02d,%03d", hours, minutes, seconds, millis)
}
