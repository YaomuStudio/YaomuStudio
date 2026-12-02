// Package modeladapter 定义 YaomuStudio 侧的模型适配规则：把业务槽位映射到
// FlashCLI OpenAI 网关的请求构造、响应解析、资源限制与错误转换。
// 规则是数据而非代码；新增模型通常只增删规则，不改通用传输层。
package modeladapter

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
)

const CurrentVersion = 1

// Rules 是一份模型适配规则文件。
type Rules struct {
	Version  int       `json:"version"`
	Adapters []Adapter `json:"adapters"`
}

// Adapter 描述一个模型/槽位的 OpenAI 适配。
type Adapter struct {
	ID           string            `json:"id"`
	Slot         string            `json:"slot"`
	Aliases      []string          `json:"aliases,omitempty"`
	ModelID      string            `json:"model_id"`
	ModelRef     string            `json:"model_ref,omitempty"`
	ModelAliases []string          `json:"model_aliases,omitempty"`
	Capabilities []string          `json:"capabilities"`
	Endpoint     string            `json:"endpoint"`
	Request      RequestRule       `json:"request"`
	Response     ResponseRule      `json:"response"`
	Limits       Limits            `json:"limits"`
	Errors       map[string]string `json:"errors"`
}

// RequestRule 描述请求构造。
type RequestRule struct {
	SystemPrompt     string         `json:"system_prompt,omitempty"`
	SystemPromptFile string         `json:"system_prompt_file,omitempty"`
	UserTemplate     string         `json:"user_template,omitempty"`
	Parameters       map[string]any `json:"parameters,omitempty"`
	Audio            *AudioRule     `json:"audio,omitempty"`
	Speech           *SpeechRule    `json:"speech,omitempty"`
	Images           []string       `json:"images,omitempty"`
	Video            string         `json:"video,omitempty"`
	Mask             string         `json:"mask,omitempty"`
	Extra            map[string]any `json:"extra,omitempty"`
}

// SpeechRule 描述 audio_speech（TTS / 克隆配音）请求构造。
type SpeechRule struct {
	Input          string `json:"input,omitempty"`
	Voice          string `json:"voice,omitempty"`
	ReferenceText  string `json:"reference_text,omitempty"`
	Instruct       string `json:"instruct,omitempty"`
	Language       string `json:"language,omitempty"`
	ResponseFormat string `json:"response_format,omitempty"`
	Speed          string `json:"speed,omitempty"`
	QualityMode    string `json:"quality_mode,omitempty"`
}

// AudioRule 描述音频类请求约束。
type AudioRule struct {
	Format     string `json:"format,omitempty"`
	SampleRate int    `json:"sample_rate,omitempty"`
	Language   string `json:"language,omitempty"`
}

// ResponseRule 描述响应解析。
type ResponseRule struct {
	Type          string            `json:"type"`
	Path          string            `json:"path,omitempty"`
	Fields        map[string]string `json:"fields,omitempty"`
	AudioEncoding string            `json:"audio_encoding,omitempty"`
	Trim          bool              `json:"trim,omitempty"`
}

// Limits 描述资源限制。
type Limits struct {
	ContextWindow int    `json:"context_window,omitempty"`
	MaxConcurrent int    `json:"max_concurrent,omitempty"`
	TimeoutMs     int    `json:"timeout_ms,omitempty"`
	Chunk         *Chunk `json:"chunk,omitempty"`
}

// Chunk 描述长文本分块。
type Chunk struct {
	MaxChars     int `json:"max_chars,omitempty"`
	OverlapChars int `json:"overlap_chars,omitempty"`
}

var validEndpoints = map[string]bool{
	"chat":                true,
	"audio_transcription": true,
	"audio_translation":   true,
	"audio_speech":        true,
	"ocr":                 true,
	"ocr_batch":           true,
	"video_erase":         true,
	"audio_separations":   true,
}

var validResponseTypes = map[string]bool{
	"text": true, "json": true, "audio": true,
}

// Load 读取并校验规则文件。
func Load(path string) (Rules, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Rules{}, err
	}
	var rules Rules
	if err := json.Unmarshal(raw, &rules); err != nil {
		return Rules{}, fmt.Errorf("decode model adapter rules: %w", err)
	}
	if err := rules.Validate(); err != nil {
		return Rules{}, err
	}
	return rules, nil
}

// Validate 校验规则完整性。
func (r Rules) Validate() error {
	if r.Version != CurrentVersion {
		return fmt.Errorf("model adapter rules: unsupported version %d", r.Version)
	}
	if len(r.Adapters) == 0 {
		return fmt.Errorf("model adapter rules: no adapters")
	}
	seen := map[string]bool{}
	for index, adapter := range r.Adapters {
		prefix := fmt.Sprintf("model adapter rules: adapters[%d]", index)
		if adapter.ID == "" {
			return fmt.Errorf("%s: id required", prefix)
		}
		if seen[adapter.ID] {
			return fmt.Errorf("%s: duplicate id %q", prefix, adapter.ID)
		}
		seen[adapter.ID] = true
		if !domain.CapabilitySlotKey(adapter.Slot).Valid() {
			return fmt.Errorf("%s: unknown slot %q", prefix, adapter.Slot)
		}
		for _, alias := range adapter.Aliases {
			if alias == adapter.Slot {
				return fmt.Errorf("%s: alias %q equals its own slot", prefix, alias)
			}
			if !domain.CapabilitySlotKey(alias).Valid() {
				return fmt.Errorf("%s: unknown alias slot %q", prefix, alias)
			}
		}
		if adapter.ModelID == "" {
			return fmt.Errorf("%s: model_id required", prefix)
		}
		if len(adapter.Capabilities) == 0 {
			return fmt.Errorf("%s: capabilities required", prefix)
		}
		if !validEndpoints[adapter.Endpoint] {
			return fmt.Errorf("%s: unknown endpoint %q", prefix, adapter.Endpoint)
		}
		if !validResponseTypes[adapter.Response.Type] {
			return fmt.Errorf("%s: unknown response type %q", prefix, adapter.Response.Type)
		}
		if adapter.Limits.ContextWindow < 0 || adapter.Limits.MaxConcurrent < 0 || adapter.Limits.TimeoutMs < 0 {
			return fmt.Errorf("%s: limits must be non-negative", prefix)
		}
		if adapter.Limits.Chunk != nil {
			if adapter.Limits.Chunk.MaxChars <= 0 {
				return fmt.Errorf("%s: chunk.max_chars must be positive", prefix)
			}
			if adapter.Limits.Chunk.OverlapChars < 0 {
				return fmt.Errorf("%s: chunk.overlap_chars must be non-negative", prefix)
			}
		}
		for code, target := range adapter.Errors {
			if code == "" || target == "" {
				return fmt.Errorf("%s: error mapping must have non-empty keys and values", prefix)
			}
			if !domain.ErrorCode(target).Valid() {
				return fmt.Errorf("%s: unknown target error code %q", prefix, target)
			}
		}
	}
	return nil
}

// Registry 提供按 id / 槽位 / 模型的规则查询。
type Registry struct {
	byID    map[string]Adapter
	bySlot  map[string][]Adapter
	byModel map[string]Adapter
}

// NewRegistry 用校验后的规则构造注册表。
func NewRegistry(rules Rules) *Registry {
	registry := &Registry{
		byID:    map[string]Adapter{},
		bySlot:  map[string][]Adapter{},
		byModel: map[string]Adapter{},
	}
	for _, adapter := range rules.Adapters {
		registry.byID[adapter.ID] = adapter
		registry.bySlot[adapter.Slot] = append(registry.bySlot[adapter.Slot], adapter)
		for _, alias := range adapter.Aliases {
			registry.bySlot[alias] = append(registry.bySlot[alias], adapter)
		}
		registry.byModel[adapter.ModelID] = adapter
	}
	return registry
}

// ByID 按适配器 ID 查询。
func (r *Registry) ByID(id string) (Adapter, bool) {
	adapter, ok := r.byID[id]
	return adapter, ok
}

// ListForSlot 返回某槽位的全部适配器（含别名）。
func (r *Registry) ListForSlot(slot string) []Adapter {
	return append([]Adapter(nil), r.bySlot[slot]...)
}

// ListForModel 返回匹配某模型 ID 的全部适配器。
func (r *Registry) ListForModel(modelID string) []Adapter {
	out := make([]Adapter, 0)
	for _, adapter := range r.byID {
		if adapter.ModelID == modelID {
			out = append(out, adapter)
		}
	}
	return out
}

// ForModel 按模型 ID 查询，返回其所属槽位与该模型的适配器。
func (r *Registry) ForModel(modelID string) (Adapter, bool) {
	adapter, ok := r.byModel[modelID]
	return adapter, ok
}
