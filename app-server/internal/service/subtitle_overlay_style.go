package service

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"strings"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/store"
)

// mlstoolsOverlayStyle 生成 mlstools video_merge 的 subtitle_list[].overlay_style。
//
// 字号规则（严格按分辨率处理）：
//   - 有原字幕（04 OCR 检测到硬字幕，fontHeightPx>0）：用原字幕字高相对短边
//     font_size = fontHeightPx / min(videoW,videoH)，替换后译文与原字幕同大。
//   - 无原字幕：用配置字号（缺省 48）按 1080p 基准换算相对短边：<=1 原样，>1 视为
//     1080p 基准像素 -> px/1080。
//   - 其余数值字段按契约双模语义：0~1 相对 / >=1 视为 1080p 基准像素，统一换算为
//     相对值交给 mlstools 再按输出分辨率缩放。
//
// 不缩放 font/bold/align/颜色/background。
func mlstoolsOverlayStyle(style *domain.SubtitleStyle, fontHeightPx, videoW, videoH int) map[string]any {
	out := map[string]any{}
	minDim := 0.0
	if videoW > 0 && videoH > 0 {
		minDim = math.Min(float64(videoW), float64(videoH))
	}

	var fontSize float64
	if fontHeightPx > 0 && minDim > 0 {
		// 有字幕：直接匹配原字幕字高。
		fontSize = float64(fontHeightPx) / minDim
	} else {
		// 无字幕：配置字号按 1080p 基准换算相对短边。
		fs := 48.0
		if style != nil && style.FontSize > 0 {
			fs = style.FontSize
		}
		if fs <= 1 {
			fontSize = fs
		} else {
			fontSize = fs / 1080.0
		}
	}
	if fontSize <= 0 {
		fontSize = 48.0 / 1080.0
	}
	if fontSize > 1 {
		fontSize = 1
	}
	out["font_size"] = round6(fontSize)

	if style == nil {
		return out
	}
	if safeFontName(style.Font) {
		out["font"] = style.Font
	}
	if style.Bold {
		out["bold"] = true
	}
	switch style.Align {
	case domain.SubtitleAlignLeft:
		out["align"] = "left"
	case domain.SubtitleAlignRight:
		out["align"] = "right"
	default:
		out["align"] = "center"
	}
	// 绝对像素按 1080p 基准换算为相对短边；相对值原样。
	relative := func(v float64) (float64, bool) {
		if v <= 0 {
			return 0, false
		}
		if v < 1 {
			return v, true
		}
		return v / 1080.0, true
	}
	if ls, ok := relative(style.LineSpacing); ok {
		out["line_spacing"] = round6(ls)
	}
	if style.Outline != nil {
		o := map[string]any{}
		if _assColour.MatchString(style.Outline.Color) {
			o["color"] = style.Outline.Color
		}
		if w, ok := relative(style.Outline.Width); ok {
			o["width"] = round6(w)
		}
		if len(o) > 0 {
			out["outline"] = o
		}
	}
	if style.Shadow != nil {
		sh := map[string]any{}
		if _assColour.MatchString(style.Shadow.Color) {
			sh["color"] = style.Shadow.Color
		}
		if b, ok := relative(style.Shadow.Blur); ok {
			sh["blur"] = round6(b)
		}
		if x, ok := relative(style.Shadow.X); ok {
			sh["x"] = round6(x)
		}
		if y, ok := relative(style.Shadow.Y); ok {
			sh["y"] = round6(y)
		}
		if len(sh) > 0 {
			out["shadow"] = sh
		}
	}
	if _assColour.MatchString(style.Background) {
		out["background"] = style.Background
	}
	return out
}

func round6(v float64) float64 {
	return math.Round(v*1e6) / 1e6
}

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
