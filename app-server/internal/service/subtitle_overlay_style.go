package service

import (
	"context"
	"encoding/json"
	"os"
	"strings"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/store"
)

// ocrSubtitleFontSummary 从 04 OCR 产物 subtitle_positions.json 读取原字幕字高与视频尺寸。
// 找不到（无硬字幕）时返回 0,0,0。
func (s *Service) ocrSubtitleFontSummary(ctx context.Context, tx *store.Tx, snap *pipelineSnapshot) (fontHeight, videoW, videoH int) {
	for _, task := range snap.tasks {
		if task.NodeKey != domain.NodeKeyExtract && task.NodeKey != domain.NodeKeyErase {
			continue
		}
		for _, id := range task.ArtifactIDs {
			asset, err := tx.GetAsset(ctx, id)
			if err != nil {
				continue
			}
			if !strings.HasSuffix(asset.Name, "subtitle_positions.json") || asset.Path == "" {
				continue
			}
			data, err := os.ReadFile(asset.Path)
			if err != nil {
				continue
			}
			var summary struct {
				VideoWidth  int `json:"video_width"`
				VideoHeight int `json:"video_height"`
				FontHeight  int `json:"font_height"`
			}
			if json.Unmarshal(data, &summary) == nil && summary.FontHeight > 0 {
				return summary.FontHeight, summary.VideoWidth, summary.VideoHeight
			}
		}
	}
	return 0, 0, 0
}

// subtitleFontSizeForBurn 计算 ffmpeg `subtitles` 烧录的 FontSize（ASS PlayRes 单位）。
//
// 规则（有/无原字幕分流，全链路与专属链路一致）：
//   - 有原字幕（fontHeightPx>0 且视频高已知）：按原字幕字高换算，
//     FontSize = fontHeightPx * 288 / videoHeight（libass 默认 PlayResY=288），
//     烧录后译文与原字幕同大。
//   - 无原字幕：按 docs/business-parity.md §5.2 的 1080p 基准换算。
//     0~1 为相对短边，>1 为 1080p 基准像素；Core 先投影到输出画面像素，
//     再换算到 PlayResY=288。缺省 48（1080p 基准）在 1080p 下约等于 13。
func subtitleFontSizeForBurn(configured float64, fontHeightPx, videoWidth, videoHeight int) int {
	if fontHeightPx > 0 && videoHeight > 0 {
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

func clampPlayResFontSize(fontSize int) int {
	if fontSize < 6 {
		return 6
	}
	if fontSize > 200 {
		return 200
	}
	return fontSize
}
