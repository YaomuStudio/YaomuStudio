package openai

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// cueBuilder 把按时间顺序送来的帧文本合并为连续 cue：
// 同一文本延续、文本变化切分、短暂空帧容忍一次。时间单位为秒。
type cueBuilder struct {
	interval     float64
	maxGapFrames int
	cues         []subtitleCue
	cur          *subtitleCue
	curKey       string
	lastSeen     float64
	gapFrames    int
}

func newCueBuilder(interval float64) *cueBuilder {
	if interval <= 0 {
		interval = 0.5
	}
	return &cueBuilder{interval: interval, maxGapFrames: 1}
}

func (b *cueBuilder) add(at float64, text string, boxes [][4]int) {
	key := cueKey(text)
	if key == "" {
		b.gapFrames++
		if b.cur != nil && b.gapFrames > b.maxGapFrames {
			b.flushAt(b.lastSeen + b.interval)
		}
		return
	}
	b.gapFrames = 0
	if b.cur != nil && key == b.curKey {
		b.lastSeen = at
		b.cur.text = text
		b.cur.boxes = append(b.cur.boxes, boxes...)
		return
	}
	if b.cur != nil {
		b.flushAt(at)
	}
	b.cur = &subtitleCue{start: at, text: text, boxes: append([][4]int{}, boxes...)}
	b.curKey = key
	b.lastSeen = at
}

func (b *cueBuilder) flushAt(end float64) {
	if b.cur == nil {
		return
	}
	if end <= b.cur.start {
		end = b.cur.start + b.interval
	}
	cue := *b.cur
	cue.end = end
	b.cues = append(b.cues, cue)
	b.cur = nil
	b.curKey = ""
	b.gapFrames = 0
}

func (b *cueBuilder) finish() {
	if b.cur != nil {
		b.flushAt(b.lastSeen + b.interval)
	}
}

// joinOCRLines 清理并合并同一帧的 OCR 行；连续重复行只保留一次。
func joinOCRLines(lines []OCRLine) string {
	out := make([]string, 0, len(lines))
	seen := make(map[string]bool, len(lines))
	for _, line := range lines {
		text := normalizeOCRText(line.Text)
		if text == "" || seen[text] {
			continue
		}
		seen[text] = true
		out = append(out, text)
	}
	return strings.Join(out, "\n")
}

func normalizeOCRText(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// filteredOCRFrame 只保留疑似字幕区域的行（下半屏、合理行高），避免把
// 顶部水印/UI 文案带进 SRT 和擦除 positions。
func filteredOCRFrame(lines []OCRLine, scaleX, scaleY float64, width, height int) (string, [][4]int) {
	if width <= 0 || height <= 0 {
		return joinOCRLines(lines), ocrLineBoxes(lines, scaleX, scaleY)
	}
	minHeight := float64(height) * 0.004
	maxHeight := float64(height) * 0.22
	minWidth := float64(width) * 0.01
	midY := float64(height) * 0.5
	texts := make([]string, 0, len(lines))
	boxes := make([][4]int, 0, len(lines))
	seen := make(map[string]bool, len(lines))
	for _, line := range lines {
		box, ok := polygonBox(line.Polygon)
		if !ok {
			continue
		}
		scaled := [4]int{
			int(math.Round(float64(box[0]) * scaleX)),
			int(math.Round(float64(box[1]) * scaleY)),
			int(math.Round(float64(box[2]) * scaleX)),
			int(math.Round(float64(box[3]) * scaleY)),
		}
		lineHeight := float64(scaled[3] - scaled[1])
		lineWidth := float64(scaled[2] - scaled[0])
		centerY := float64(scaled[1]+scaled[3]) / 2
		if centerY < midY || lineHeight < minHeight || lineHeight > maxHeight || lineWidth < minWidth {
			continue
		}
		text := normalizeOCRText(line.Text)
		if text == "" || seen[text] {
			continue
		}
		seen[text] = true
		texts = append(texts, text)
		boxes = append(boxes, scaled)
	}
	if len(boxes) == 0 {
		// 没有命中字幕区域时回退全部行，避免对顶部字幕视频产出空结果。
		return joinOCRLines(lines), ocrLineBoxes(lines, scaleX, scaleY)
	}
	return strings.Join(texts, "\n"), boxes
}

// ocrLineBoxes 把 OCR 行多边形换算成矩形；无效多边形跳过。
func ocrLineBoxes(lines []OCRLine, scaleX, scaleY float64) [][4]int {
	boxes := make([][4]int, 0, len(lines))
	for _, line := range lines {
		box, ok := polygonBox(line.Polygon)
		if !ok {
			continue
		}
		boxes = append(boxes, [4]int{
			int(math.Round(float64(box[0]) * scaleX)),
			int(math.Round(float64(box[1]) * scaleY)),
			int(math.Round(float64(box[2]) * scaleX)),
			int(math.Round(float64(box[3]) * scaleY)),
		})
	}
	return boxes
}

func polygonBox(polygon []any) ([4]int, bool) {
	if len(polygon) < 4 {
		return [4]int{}, false
	}
	minX, minY := math.MaxFloat64, math.MaxFloat64
	maxX, maxY := -math.MaxFloat64, -math.MaxFloat64
	for _, raw := range polygon {
		point, ok := raw.([]any)
		if !ok || len(point) < 2 {
			continue
		}
		x, okX := toFloat(point[0])
		y, okY := toFloat(point[1])
		if !okX || !okY {
			continue
		}
		minX = math.Min(minX, x)
		minY = math.Min(minY, y)
		maxX = math.Max(maxX, x)
		maxY = math.Max(maxY, y)
	}
	if minX == math.MaxFloat64 || maxX <= minX || maxY <= minY {
		return [4]int{}, false
	}
	return [4]int{int(math.Round(minX)), int(math.Round(minY)), int(math.Round(maxX)), int(math.Round(maxY))}, true
}

// unionBoxes 返回所有矩形的并集；空列表返回 ok=false。
func unionBoxes(boxes [][4]int) ([4]int, bool) {
	if len(boxes) == 0 {
		return [4]int{}, false
	}
	union := boxes[0]
	for _, box := range boxes[1:] {
		union[0] = minInt(union[0], box[0])
		union[1] = minInt(union[1], box[1])
		union[2] = maxInt(union[2], box[2])
		union[3] = maxInt(union[3], box[3])
	}
	return union, true
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// sortBoxes 返回按 y、x 排序的矩形拷贝，保证 positions 输出稳定。
func sortBoxes(boxes [][4]int) [][4]int {
	out := append([][4]int{}, boxes...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i][1] != out[j][1] {
			return out[i][1] < out[j][1]
		}
		return out[i][0] < out[j][0]
	})
	return out
}

// cueKey 用于跨帧比较：忽略空白与大小写差异，减少 OCR 抖动造成的切分。
func cueKey(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(text), ""))
}

// renderOCRSRT 按 Core 04 契约输出 UTF-8 SRT；cue 文本保留 OCR 的多行结构。
func renderOCRSRT(cues []subtitleCue) string {
	if len(cues) == 0 {
		return ""
	}
	blocks := make([]string, 0, len(cues))
	for index, cue := range cues {
		blocks = append(blocks, fmt.Sprintf("%d\n%s --> %s\n%s",
			index+1, formatSRTTime(cue.start), formatSRTTime(cue.end), cue.text))
	}
	return strings.Join(blocks, "\n\n") + "\n"
}
