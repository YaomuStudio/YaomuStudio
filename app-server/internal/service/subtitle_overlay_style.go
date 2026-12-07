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
//   - 无原字幕：用配置字号（缺省 48，已是 PlayRes 单位，随分辨率等比缩放）。
func subtitleFontSizeForBurn(configured float64, fontHeightPx, videoHeight int) int {
	fontSize := 48
	if configured >= 6 && configured <= 200 {
		fontSize = int(configured)
	}
	if fontHeightPx > 0 && videoHeight > 0 {
		converted := int(float64(fontHeightPx)*288.0/float64(videoHeight) + 0.5)
		if converted < 6 {
			converted = 6
		}
		if converted > 200 {
			converted = 200
		}
		fontSize = converted
	}
	return fontSize
}
