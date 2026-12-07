package openai

import "math"

// ocrVideoMeta 是 OCR/擦除共用的源视频元数据。
type ocrVideoMeta struct {
	Duration float64
	FPS      float64
	Width    int
	Height   int
}

// srtPosition 是 srt_positions.json 的一条字幕位置；时间同时给出字符串和毫秒。
type srtPosition struct {
	Index      int      `json:"index"`
	Text       string   `json:"text"`
	StartTime  string   `json:"start_time"`
	EndTime    string   `json:"end_time"`
	StartMS    int64    `json:"start_ms"`
	EndMS      int64    `json:"end_ms"`
	StartFrame int      `json:"start_frame"`
	EndFrame   int      `json:"end_frame"`
	BBox       [4]int   `json:"bbox"`
	Boxes      [][4]int `json:"boxes"`
}

type eraseRect struct {
	X1 int `json:"x1"`
	Y1 int `json:"y1"`
	X2 int `json:"x2"`
	Y2 int `json:"y2"`
}

type eraseCenter struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// subtitlePositions 是 subtitle_positions.json 的源视频/字幕区域摘要。
type subtitlePositions struct {
	VideoWidth               int         `json:"video_width"`
	VideoHeight              int         `json:"video_height"`
	FPS                      float64     `json:"fps"`
	SubtitleRegion           eraseRect   `json:"subtitle_region"`
	FontHeight               int         `json:"font_height"`
	Center                   eraseCenter `json:"center"`
	DetectionsCount          int         `json:"detections_count"`
	PositionGroupsCount      int         `json:"position_groups_count"`
	SelectedGroupFrames      int         `json:"selected_group_frames"`
	SelectedGroupUniqueTexts int         `json:"selected_group_unique_texts"`
	TextIsChanging           bool        `json:"text_is_changing"`
}

// buildOCRPositions 把 OCR cue 换算为擦除定位文档。没有有效 bbox 时返回 ok=false。
func buildOCRPositions(cues []subtitleCue, meta ocrVideoMeta) ([]srtPosition, subtitlePositions, bool) {
	positions := make([]srtPosition, 0, len(cues))
	allBoxes := make([][4]int, 0, len(cues))
	fontHeight := 0
	texts := map[string]bool{}
	for _, cue := range cues {
		bbox, ok := unionBoxes(cue.boxes)
		if !ok {
			continue
		}
		bbox = clampBox(bbox, meta.Width, meta.Height)
		if bbox[2] <= bbox[0] || bbox[3] <= bbox[1] {
			continue
		}
		index := len(positions) + 1
		startMS := int64(math.Round(cue.start * 1000))
		endMS := int64(math.Round(cue.end * 1000))
		if endMS <= startMS {
			endMS = startMS + 1
		}
		startFrame := frameAt(cue.start, meta.FPS)
		endFrame := frameAt(cue.end, meta.FPS) - 1
		if endFrame < startFrame {
			endFrame = startFrame
		}
		positions = append(positions, srtPosition{
			Index: index, Text: cue.text,
			StartTime: formatSRTTime(cue.start), EndTime: formatSRTTime(cue.end),
			StartMS: startMS, EndMS: endMS,
			StartFrame: startFrame, EndFrame: endFrame,
			BBox: bbox, Boxes: sortBoxes(cue.boxes),
		})
		allBoxes = append(allBoxes, cue.boxes...)
		if height := bbox[3] - bbox[1]; height > fontHeight {
			fontHeight = height
		}
		texts[cueKey(cue.text)] = true
	}
	region, ok := unionBoxes(allBoxes)
	if !ok {
		return nil, subtitlePositions{}, false
	}
	region = clampBox(region, meta.Width, meta.Height)
	summary := subtitlePositions{
		VideoWidth: meta.Width, VideoHeight: meta.Height, FPS: meta.FPS,
		SubtitleRegion:           eraseRect{X1: region[0], Y1: region[1], X2: region[2], Y2: region[3]},
		FontHeight:               fontHeight,
		Center:                   eraseCenter{X: (region[0] + region[2]) / 2, Y: (region[1] + region[3]) / 2},
		DetectionsCount:          len(allBoxes),
		PositionGroupsCount:      1,
		SelectedGroupFrames:      len(positions),
		SelectedGroupUniqueTexts: len(texts),
		TextIsChanging:           len(texts) > 1,
	}
	return positions, summary, true
}

func frameAt(seconds, fps float64) int {
	if fps <= 0 || !isFinite(seconds) {
		return 0
	}
	return int(math.Round(math.Max(0, seconds) * fps))
}

func clampBox(box [4]int, width, height int) [4]int {
	clamped := box
	clamped[0] = maxInt(0, minInt(clamped[0], width))
	clamped[1] = maxInt(0, minInt(clamped[1], height))
	clamped[2] = maxInt(0, minInt(clamped[2], width))
	clamped[3] = maxInt(0, minInt(clamped[3], height))
	if clamped[2] < clamped[0] {
		clamped[0], clamped[2] = clamped[2], clamped[0]
	}
	if clamped[3] < clamped[1] {
		clamped[1], clamped[3] = clamped[3], clamped[1]
	}
	return clamped
}
