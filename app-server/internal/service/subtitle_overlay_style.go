package service

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"sort"
	"strings"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/store"
)

// 原字幕字高不应超过画面短边的 12%；超过说明历史 OCR 摘要把多行/整块并集 bbox
// 当成了单行字高，直接使用会把译文烧成半屏大小，必须回退配置字号。
const maxOCRSubtitleFontHeightRatio = 0.12

type ocrSubtitlePositionsSummary struct {
	VideoWidth  int `json:"video_width"`
	VideoHeight int `json:"video_height"`
	FontHeight  int `json:"font_height"`
}

type ocrSubtitlePositionCue struct {
	BBox  [4]int   `json:"bbox"`
	Boxes [][4]int `json:"boxes"`
}

// ocrSubtitleFontSummary 从 04/05 OCR 产物读取原字幕字高与视频尺寸。
// 找不到有效原字幕时返回 0,0,0；有原字幕时优先用 srt_positions.json 的逐框高度
// 中位数，兼容历史 subtitle_positions.json 把多行并集高度写入 font_height 的坏数据。
func (s *Service) ocrSubtitleFontSummary(ctx context.Context, tx *store.Tx, snap *pipelineSnapshot) (fontHeight, videoW, videoH int) {
	tasks := make([]domain.Task, 0, len(snap.tasks))
	for _, task := range snap.tasks {
		if task.NodeKey != domain.NodeKeyExtract && task.NodeKey != domain.NodeKeyErase {
			continue
		}
		tasks = append(tasks, task)
	}
	// 新任务优先；同一任务同时含 positions 与 summary 时两者一起判定。
	sort.SliceStable(tasks, func(i, j int) bool {
		if !tasks[i].CreatedAt.Equal(tasks[j].CreatedAt) {
			return tasks[i].CreatedAt.After(tasks[j].CreatedAt)
		}
		return tasks[i].ID > tasks[j].ID
	})
	for _, task := range tasks {
		var summary ocrSubtitlePositionsSummary
		hasSummary := false
		var boxHeights []int
		for _, id := range task.ArtifactIDs {
			asset, err := tx.GetAsset(ctx, id)
			if err != nil || asset.Path == "" {
				continue
			}
			switch {
			case strings.HasSuffix(asset.Name, "subtitle_positions.json"):
				data, err := os.ReadFile(asset.Path)
				if err != nil || json.Unmarshal(data, &summary) != nil {
					continue
				}
				hasSummary = true
			case strings.HasSuffix(asset.Name, "srt_positions.json"):
				data, err := os.ReadFile(asset.Path)
				if err != nil {
					continue
				}
				boxHeights = append(boxHeights, subtitlePositionBoxHeights(data)...)
			}
		}
		videoW, videoH = 0, 0
		if hasSummary {
			videoW, videoH = summary.VideoWidth, summary.VideoHeight
		}
		if median := medianPositiveInt(boxHeights); plausibleOCRSubtitleFontHeight(median, videoW, videoH) {
			return median, videoW, videoH
		}
		if hasSummary && plausibleOCRSubtitleFontHeight(summary.FontHeight, videoW, videoH) {
			return summary.FontHeight, videoW, videoH
		}
	}
	return 0, 0, 0
}

// subtitlePositionBoxHeights 返回每条 cue 的单行字高中位数；再由调用方对 cue
// 取中位数。按 cue 而不是按识别框计数，避免顶部提示/水印重复帧拉偏结果。
func subtitlePositionBoxHeights(data []byte) []int {
	var cues []ocrSubtitlePositionCue
	if json.Unmarshal(data, &cues) != nil {
		return nil
	}
	heights := make([]int, 0, len(cues))
	for _, cue := range cues {
		boxes := cue.Boxes
		if len(boxes) == 0 {
			boxes = [][4]int{cue.BBox}
		}
		cueHeights := make([]int, 0, len(boxes))
		for _, box := range boxes {
			if height := box[3] - box[1]; height > 0 {
				cueHeights = append(cueHeights, height)
			}
		}
		if median := medianPositiveInt(cueHeights); median > 0 {
			heights = append(heights, median)
		}
	}
	return heights
}

func medianPositiveInt(values []int) int {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]int(nil), values...)
	sort.Ints(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 0 {
		return int(math.Round(float64(sorted[mid-1]+sorted[mid]) / 2))
	}
	return sorted[mid]
}

func plausibleOCRSubtitleFontHeight(fontHeight, videoWidth, videoHeight int) bool {
	if fontHeight <= 0 {
		return false
	}
	if videoWidth > 0 && videoHeight > 0 {
		minSide := videoWidth
		if videoHeight < minSide {
			minSide = videoHeight
		}
		return float64(fontHeight) <= float64(minSide)*maxOCRSubtitleFontHeightRatio
	}
	if videoHeight > 0 {
		return float64(fontHeight) <= float64(videoHeight)*maxOCRSubtitleFontHeightRatio
	}
	return true
}

// subtitleFontSizeForBurn 计算 ffmpeg `subtitles` 烧录的 FontSize（ASS PlayRes 单位）。
//
// 规则（有/无原字幕分流，全链路与专属链路一致）：
//   - 有原字幕（fontHeightPx>0 且视频高已知、且比例合理）：按原字幕字高换算，
//     FontSize = fontHeightPx * 288 / videoHeight（libass 默认 PlayResY=288），
//     烧录后译文与原字幕同大。
//   - 无原字幕（或历史原字幕字高异常）：按 docs/business-parity.md §5.2 的 1080p 基准换算。
//     0~1 为相对短边，>1 为 1080p 基准像素；Core 先投影到输出画面像素，
//     再换算到 PlayResY=288。缺省 48（1080p 基准）在 1080p 下约等于 13。
func subtitleFontSizeForBurn(configured float64, fontHeightPx, videoWidth, videoHeight int) int {
	if fontHeightPx > 0 && videoHeight > 0 &&
		plausibleOCRSubtitleFontHeight(fontHeightPx, videoWidth, videoHeight) {
		return clampPlayResFontSize(int(float64(fontHeightPx)*288.0/float64(videoHeight) + 0.5))
	}
	if configured <= 0 {
		configured = 48
	}
	var pixels float64
	if configured <= 1 {
		shortSide := videoWidth
		if shortSide <= 0 || (videoHeight > 0 && videoHeight < shortSide) {
			shortSide = videoHeight
		}
		if shortSide <= 0 {
			shortSide = 1080
		}
		pixels = configured * float64(shortSide)
	} else if videoHeight > 0 {
		pixels = configured * float64(videoHeight) / 1080.0
	} else {
		// 无画面尺寸时按 1080p 输出理解，保持字段可预览。
		pixels = configured
	}
	baseHeight := videoHeight
	if baseHeight <= 0 {
		baseHeight = 1080
	}
	return clampPlayResFontSize(int(pixels*288.0/float64(baseHeight) + 0.5))
}

// styleLengthForPlayRes 把描边/阴影长度换算到目标 ASS PlayRes：
// [0,1) 相对字号；≥1 为 1080p 基准像素，按 PlayResY/1080 换算。
func styleLengthForPlayRes(value float64, fontSize, playResY int) float64 {
	if value <= 0 || playResY <= 0 {
		return 0
	}
	if value < 1 {
		return math.Round(value*float64(fontSize)*100) / 100
	}
	return math.Round(value*float64(playResY)/1080.0*100) / 100
}

func clampPlayResFontSize(fontSize int) int {
	if fontSize < 6 {
		return 6
	}
	if fontSize > 200 {
		return 200
	}
	return fontSize
}
