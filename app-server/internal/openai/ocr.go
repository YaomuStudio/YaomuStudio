package openai

import (
	"context"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

// OCRLine 是 ocr.result 里的一行文字（含多边形）。
type OCRLine struct {
	Text    string  `json:"text"`
	Score   float64 `json:"score"`
	Polygon []any   `json:"polygon"`
}

// OCRImage 是单张图的 OCR 结果。
type OCRImage struct {
	Index  int       `json:"index"`
	Width  int       `json:"width"`
	Height int       `json:"height"`
	Text   string    `json:"text"`
	Lines  []OCRLine `json:"lines"`
}

// OCRResult 是 /v1/ocr 返回的 ocr.result 结构（文字 + 每图行与多边形）。
type OCRResult struct {
	Text   string     `json:"text"`
	Images []OCRImage `json:"images"`
}

// OCR 对单张图片执行 OCR，返回 ocr.result（文字与行多边形）。
//
// 这是帧级管线（视频抽帧 → 逐帧 OCR → 时间戳映射）的传输原语；
// 抽帧与时间戳映射在 Core 侧完成，不属于本传输层。
func (c *Client) OCR(ctx context.Context, adapter modeladapter.Adapter, imagePath string) (OCRResult, error) {
	result, err := c.Invoke(ctx, adapter, Input{Values: map[string]string{"image.path": imagePath}})
	if err != nil {
		return OCRResult{}, err
	}
	return parseOCRResult(result.Object), nil
}

// parseOCRResult 解析 /v1/ocr 的 {text, images} 结构；单图与批量结果共用。
func parseOCRResult(object map[string]any) OCRResult {
	var ocr OCRResult
	ocr.Text, _ = object["text"].(string)
	if rawImages, ok := object["images"].([]any); ok {
		for _, raw := range rawImages {
			image, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			ocr.Images = append(ocr.Images, parseOCRImage(image))
		}
	}
	return ocr
}

func parseOCRImage(image map[string]any) OCRImage {
	item := OCRImage{}
	item.Index, _ = toInt(image["index"])
	item.Width, _ = toInt(image["width"])
	item.Height, _ = toInt(image["height"])
	item.Text, _ = image["text"].(string)
	if rawLines, ok := image["lines"].([]any); ok {
		for _, rawLine := range rawLines {
			line, ok := rawLine.(map[string]any)
			if !ok {
				continue
			}
			l := OCRLine{}
			l.Text, _ = line["text"].(string)
			l.Score, _ = toFloat(line["score"])
			if poly, ok := line["polygon"].([]any); ok {
				l.Polygon = poly
			}
			item.Lines = append(item.Lines, l)
		}
	}
	return item
}

func toInt(value any) (int, bool) {
	switch v := value.(type) {
	case float64:
		return int(v), true
	case int:
		return v, true
	case int64:
		return int(v), true
	default:
		return 0, false
	}
}

func toFloat(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	default:
		return 0, false
	}
}
