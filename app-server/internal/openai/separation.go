package openai

import (
	"context"
	"fmt"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

// SeparatedStem 是 /v1/audio/separations 返回的一个 stem 产物。
type SeparatedStem struct {
	Type       string // voice / ambience
	Format     string // wav / mp3
	Path       string // 服务端本地路径
	DurationMs int64  // 输入/输出音频时长（毫秒），供产物 meta 使用
}

// Separate 调用音频分离，返回各 stem 的服务端本地路径。
//
// 输出目录由规则参数 output_directory 指定（服务端直接写入），路径需在
// 调用方（Core）可读的共享文件系统内。
func (c *Client) Separate(ctx context.Context, adapter modeladapter.Adapter, audioPath, outputDir string) ([]SeparatedStem, error) {
	result, err := c.Invoke(ctx, adapter, Input{Values: map[string]string{
		"input":            audioPath,
		"output_directory": outputDir,
	}})
	if err != nil {
		return nil, err
	}
	stems, err := parseStems(result.Object["stems"])
	if err != nil {
		return nil, err
	}
	if input, ok := result.Object["input"].(map[string]any); ok {
		if duration, ok := input["duration"].(float64); ok && duration > 0 {
			ms := int64(duration*1000 + 0.5)
			for i := range stems {
				stems[i].DurationMs = ms
			}
		}
	}
	return stems, nil
}

func parseStems(raw any) ([]SeparatedStem, error) {
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("openai: separation stems not an array")
	}
	stems := make([]SeparatedStem, 0, len(items))
	for _, item := range items {
		record, ok := item.(map[string]any)
		if !ok {
			continue
		}
		stem := SeparatedStem{}
		if t, ok := record["type"].(string); ok {
			stem.Type = t
		}
		if f, ok := record["format"].(string); ok {
			stem.Format = f
		}
		if p, ok := record["path"].(string); ok {
			stem.Path = p
		}
		if stem.Type == "" || stem.Path == "" {
			return nil, fmt.Errorf("openai: separation stem missing type/path")
		}
		stems = append(stems, stem)
	}
	if len(stems) == 0 {
		return nil, fmt.Errorf("openai: separation produced no stems")
	}
	return stems, nil
}
