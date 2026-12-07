package service

import (
	"encoding/binary"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
)

// normalizeSubtitleEncoding 把常见的非 UTF-8 字幕（Windows 导出的 UTF-16LE/BE，
// 带或不带 BOM）转成 UTF-8，避免 `-->` 被 NUL 字节拆开导致解析失败。
func normalizeSubtitleEncoding(data []byte) []byte {
	if len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF {
		return data[3:]
	}
	if len(data) >= 2 && data[0] == 0xFF && data[1] == 0xFE {
		return utf16BytesToUTF8(data[2:], binary.LittleEndian)
	}
	if len(data) >= 2 && data[0] == 0xFE && data[1] == 0xFF {
		return utf16BytesToUTF8(data[2:], binary.BigEndian)
	}
	// 无 BOM 的 UTF-16：纯文本里出现大量 NUL 字节基本只可能是 UTF-16。
	if len(data) >= 4 && len(data)%2 == 0 {
		var nul, nulOdd, nulEven int
		for i := 0; i < len(data); i++ {
			if data[i] != 0 {
				continue
			}
			nul++
			if i%2 == 0 {
				nulEven++
			} else {
				nulOdd++
			}
		}
		if nul > len(data)/8 {
			if nulOdd >= nulEven {
				return utf16BytesToUTF8(data, binary.LittleEndian)
			}
			return utf16BytesToUTF8(data, binary.BigEndian)
		}
	}
	return data
}

func utf16BytesToUTF8(data []byte, order binary.ByteOrder) []byte {
	n := len(data) / 2
	units := make([]uint16, n)
	for i := 0; i < n; i++ {
		units[i] = order.Uint16(data[i*2:])
	}
	return []byte(string(utf16.Decode(units)))
}

// SRT 解析上限：节点产物是受控适配器输出，但仍按不可信输入处理，
// 避免一个畸形字幕文件把 Core 内存打满。
const maxSubtitleBytes = 32 << 20

// parseSRT 把 SRT 文本解析为句段输入（时间、文本、换行）。
//
// 只支持标准 SRT：可选序号行、`HH:MM:SS,mmm --> HH:MM:SS,mmm`（毫秒分隔符
// 接受逗号或点）、后续文本行以空行结束。解析后复用 domain.ValidateSegmentInputs
// 校验时间窗与非重叠；不做跨媒体的时长越界判断（需要媒体元数据，由预检负责）。
func parseSRT(data []byte) ([]domain.SegmentInput, error) {
	if len(data) == 0 {
		return nil, invalidRequestf("subtitle is empty")
	}
	if len(data) > maxSubtitleBytes {
		return nil, invalidRequestf("subtitle exceeds %d bytes", maxSubtitleBytes)
	}
	original := data
	data = normalizeSubtitleEncoding(data)
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")

	blocks := splitSRTBlocks(text)
	if len(blocks) == 0 {
		return nil, invalidRequestf("subtitle has no cues")
	}
	segments := make([]domain.SegmentInput, 0, len(blocks))
	for i, block := range blocks {
		// 跳过不含时间轴的非 cue 块（WEBVTT 头、标题/元数据等），
		// 避免因为第 1 块是头部而整份文件被判为畸形。
		if !blockHasTiming(block) {
			continue
		}
		segment, err := parseSRTBlock(block)
		if err != nil {
			return nil, fmt.Errorf("subtitle cue %d: %w", i+1, err)
		}
		segments = append(segments, segment)
	}
	if len(segments) == 0 {
		return nil, invalidRequestf("subtitle has no cues%s", subtitleFormatHint(original, text))
	}
	if err := domain.ValidateSegmentInputs(segments); err != nil {
		return nil, err
	}
	return segments, nil
}

// subtitleFormatHint 在“无可用 cue”时回带结构化线索，便于在本地日志里直接判断格式，
// 无需外传整份字幕：非空行数、是否含 `-->`/`:`、以及一行时间轴样本（不含对白正文）。
func subtitleFormatHint(original []byte, text string) string {
	nonEmpty := 0
	hasArrow := false
	hasColon := false
	sample := ""
	first := ""
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		nonEmpty++
		if first == "" {
			first = t
		}
		if strings.Contains(t, "-->") {
			hasArrow = true
		}
		if strings.Contains(t, ":") {
			hasColon = true
		}
		if sample == "" && (strings.Contains(t, "-->") || strings.Contains(t, ":")) {
			sample = t
		}
	}
	if nonEmpty == 0 {
		return " (empty)"
	}
	if sample == "" {
		// 没有时间轴行时回退到首行，便于判断文件到底是什么格式（截断）。
		sample = first
	}
	runes := []rune(sample)
	if len(runes) > 60 {
		sample = string(runes[:60]) + "…"
	}
	head := original
	if len(head) > 16 {
		head = head[:16]
	}
	return fmt.Sprintf(" (lines=%d, has_arrow=%v, has_colon=%v, bytes=%d, head=%x, sample=%q)", nonEmpty, hasArrow, hasColon, len(original), head, sample)
}

// splitSRTBlocks 按空行切分 cue；忽略文件首尾与块间的多余空白。
func splitSRTBlocks(text string) [][]string {
	lines := strings.Split(text, "\n")
	blocks := make([][]string, 0)
	current := make([]string, 0)
	flush := func() {
		for len(current) > 0 && strings.TrimSpace(current[0]) == "" {
			current = current[1:]
		}
		for len(current) > 0 && strings.TrimSpace(current[len(current)-1]) == "" {
			current = current[:len(current)-1]
		}
		if len(current) > 0 {
			blocks = append(blocks, current)
		}
		current = make([]string, 0)
	}
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		current = append(current, line)
	}
	flush()
	return blocks
}

func parseSRTBlock(lines []string) (domain.SegmentInput, error) {
	if len(lines) == 0 {
		return domain.SegmentInput{}, invalidRequestf("empty cue")
	}
	// 不假定序号/时间轴的固定行号：块内扫描「一行内出现 ≥2 个时间戳」的行作为
	// 时间轴，兼容前置多余行、缺序号、以及任意箭头/分隔符（`-->`/`->`/`→`/`~>`…）。
	timingIndex := -1
	for i, line := range lines {
		if len(srtTimingTokens(line)) >= 2 {
			timingIndex = i
			break
		}
	}
	if timingIndex < 0 {
		return domain.SegmentInput{}, invalidRequestf("timing line missing -->")
	}
	start, end, err := parseSRTTiming(lines[timingIndex])
	if err != nil {
		return domain.SegmentInput{}, err
	}
	body := lines[timingIndex+1:]
	for i := range body {
		body[i] = strings.TrimRight(body[i], " \t")
	}
	return domain.SegmentInput{
		StartMs: start,
		EndMs:   end,
		Text:    strings.TrimSpace(strings.Join(body, "\n")),
	}, nil
}

func isSRTIndex(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// srtTimeTokenRe 匹配字幕时间戳：HH:MM:SS 或 MM:SS，毫秒(,mmm/.mmm)可省略。
// 用「一行内两个时间戳」定位时间轴，因此不依赖具体箭头字符（`-->`/`->`/`→`/`~>`…）。
var srtTimeTokenRe = regexp.MustCompile(`(?:\d{1,2}:)?\d{1,2}:\d{2}(?:[,.]\d{1,3})?`)

// srtTimingTokens 返回一行内合法的时间戳文本；毫秒位多于 3 位（如 ,1234）的视为非法忽略。
func srtTimingTokens(line string) []string {
	locs := srtTimeTokenRe.FindAllStringIndex(line, -1)
	tokens := make([]string, 0, len(locs))
	for _, loc := range locs {
		if loc[1] < len(line) && line[loc[1]] >= '0' && line[loc[1]] <= '9' {
			continue
		}
		tokens = append(tokens, line[loc[0]:loc[1]])
	}
	return tokens
}

// blockHasTiming 报告块内是否存在时间轴行（含 ≥2 个时间戳）。
func blockHasTiming(lines []string) bool {
	for _, line := range lines {
		if len(srtTimingTokens(line)) >= 2 {
			return true
		}
	}
	return false
}

// parseSRTTiming 解析一行的起止时间戳；不依赖具体箭头/分隔符。
func parseSRTTiming(line string) (domain.Millis, domain.Millis, error) {
	tokens := srtTimingTokens(line)
	if len(tokens) < 2 {
		return 0, 0, invalidRequestf("timing line missing -->")
	}
	start, err := parseSRTTime(tokens[0])
	if err != nil {
		return 0, 0, err
	}
	end, err := parseSRTTime(tokens[1])
	if err != nil {
		return 0, 0, err
	}
	if end <= start {
		return 0, 0, invalidRequestf("cue end %d <= start %d", end, start)
	}
	return start, end, nil
}

// parseSRTTime 解析 HH:MM:SS,mmm；允许点号毫秒分隔符与周边空白。
func parseSRTTime(raw string) (domain.Millis, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, invalidRequestf("empty timestamp")
	}
	// 时间戳后的 `position:...` 等提示不是时间的一部分。
	if fields := strings.Fields(value); len(fields) > 0 {
		value = fields[0]
	}
	value = strings.Replace(value, ",", ".", 1)
	parts := strings.Split(value, ":")
	var hoursPart, minutesPart, secondsPart string
	switch len(parts) {
	case 3:
		hoursPart, minutesPart, secondsPart = parts[0], parts[1], parts[2]
	case 2: // 兼容省略小时的 MM:SS,mmm
		hoursPart, minutesPart, secondsPart = "0", parts[0], parts[1]
	default:
		return 0, invalidRequestf("timestamp %q must be HH:MM:SS,mmm", raw)
	}
	hours, err := strconv.ParseInt(hoursPart, 10, 64)
	if err != nil || hours < 0 {
		return 0, invalidRequestf("invalid timestamp hours in %q", raw)
	}
	minutes, err := strconv.ParseInt(minutesPart, 10, 64)
	if err != nil || minutes < 0 || minutes > 59 {
		return 0, invalidRequestf("invalid timestamp minutes in %q", raw)
	}
	seconds, millis, err := parseSRTSeconds(secondsPart)
	if err != nil {
		return 0, invalidRequestf("invalid timestamp seconds in %q", raw)
	}
	if seconds < 0 || seconds > 59 || millis < 0 || millis > 999 {
		return 0, invalidRequestf("invalid timestamp seconds in %q", raw)
	}
	if hours > math.MaxInt64/3600000 {
		return 0, invalidRequestf("timestamp overflow in %q", raw)
	}
	total := ((hours*60+minutes)*60 + seconds) * 1000
	return domain.Millis(total + millis), nil
}

func parseSRTSeconds(raw string) (int64, int64, error) {
	parts := strings.SplitN(raw, ".", 2)
	seconds, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, 0, err
	}
	var millis int64
	if len(parts) == 2 {
		frac := parts[1]
		if len(frac) == 0 || len(frac) > 3 {
			return 0, 0, fmt.Errorf("invalid millisecond fraction %q", frac)
		}
		for len(frac) < 3 {
			frac += "0"
		}
		millis, err = strconv.ParseInt(frac, 10, 64)
		if err != nil {
			return 0, 0, err
		}
	}
	return seconds, millis, nil
}
