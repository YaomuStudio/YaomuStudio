package openai

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

// 本文件把 OpenAI `/v1/audio/transcriptions` 的 verbose_json 结果合成为
// Core 04 节点要求的唯一 ``source.srt``。时序来源是 verbose_json 的
// `segments`（{start,end,text}，秒）；`words` 默认 null，不作为时序来源。

// asrSegment 是 verbose_json.segments 里的一条分段。
type asrSegment struct {
	start float64
	end   float64
	text  string
}

type subtitleCue struct {
	start float64
	end   float64
	text  string
	// boxes 是 OCR cue 的字幕区域（源视频坐标，[x1,y1,x2,y2]）；ASR 不用。
	boxes [][4]int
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

// srtFromTranscription 从 verbose_json 提取的 fields（segments）合成 SRT。
func srtFromTranscription(fields map[string]any) (string, error) {
	segments, err := normalizeSegments(fields["segments"])
	if err != nil {
		return "", err
	}
	if len(segments) == 0 {
		return "", fmt.Errorf("openai: asr result has no segments")
	}
	cues := make([]subtitleCue, 0, len(segments))
	for _, segment := range segments {
		if strings.TrimSpace(segment.text) == "" {
			continue
		}
		cues = append(cues, subtitleCue{start: segment.start, end: segment.end, text: segment.text})
	}
	if len(cues) == 0 {
		return "", fmt.Errorf("openai: asr result has no segment text")
	}
	return renderSRT(fixCues(cues)), nil
}

// normalizeSegments 解析 OpenAI verbose_json.segments（{"start","end","text"}，秒）。
func normalizeSegments(raw any) ([]asrSegment, error) {
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("openai: asr segments not an array")
	}
	segments := make([]asrSegment, 0, len(items))
	for _, item := range items {
		record, ok := item.(map[string]any)
		if !ok {
			continue
		}
		text, _ := record["text"].(string)
		if strings.TrimSpace(text) == "" {
			continue
		}
		start, hasStart := finiteNumber(record["start"])
		end, hasEnd := finiteNumber(record["end"])
		if !hasStart || !hasEnd {
			continue
		}
		if start < 0 {
			start = 0
		}
		if end < start {
			end = start
		}
		segments = append(segments, asrSegment{start: start, end: end, text: text})
	}
	return segments, nil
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
