package modeladapter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func validRules(t *testing.T) Rules {
	t.Helper()
	var rules Rules
	if err := json.Unmarshal([]byte(`{
		"version": 1,
		"adapters": [
			{
				"id": "asr.default",
				"slot": "asr",
				"model_id": "asr/whisper",
				"capabilities": ["transcription"],
				"endpoint": "audio_transcription",
				"request": {"audio": {"format": "wav", "sample_rate": 16000}},
				"response": {"type": "text", "path": "text", "trim": true},
				"limits": {"context_window": 30000, "max_concurrent": 1, "timeout_ms": 120000},
				"errors": {"RATE_LIMITED": "RESOURCE_EXHAUSTED"}
			}
		]
	}`), &rules); err != nil {
		t.Fatalf("decode rules: %v", err)
	}
	return rules
}

func TestValidateAcceptsValidRules(t *testing.T) {
	if err := validRules(t).Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestValidateRejectsUnknownSlotAndDuplicateID(t *testing.T) {
	rules := validRules(t)
	rules.Adapters[0].Slot = "unknown"
	if err := rules.Validate(); err == nil {
		t.Fatal("expected unknown slot error")
	}
	rules = validRules(t)
	rules.Adapters = append(rules.Adapters, rules.Adapters[0])
	if err := rules.Validate(); err == nil {
		t.Fatal("expected duplicate id error")
	}
}

func TestRegistryQueriesBySlotAndModel(t *testing.T) {
	registry := NewRegistry(validRules(t))
	if len(registry.ListForSlot("asr")) != 1 {
		t.Fatalf("asr adapters = %+v", registry.ListForSlot("asr"))
	}
	if _, ok := registry.ForModel("asr/whisper"); !ok {
		t.Fatal("expected model lookup to succeed")
	}
	if _, ok := registry.ByID("asr.default"); !ok {
		t.Fatal("expected id lookup to succeed")
	}
}

func TestLoadReadsFileAndValidates(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rules.json")
	rules := validRules(t)
	raw, err := json.Marshal(rules)
	if err != nil {
		t.Fatalf("marshal rules: %v", err)
	}
	if err := writeFile(path, raw); err != nil {
		t.Fatalf("write rules: %v", err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loaded.Version != 1 || len(loaded.Adapters) != 1 {
		t.Fatalf("loaded rules = %+v", loaded)
	}
}

func writeFile(path string, data []byte) error {
	return os.WriteFile(path, data, 0o600)
}

func TestExampleRulesFileLoads(t *testing.T) {
	rules, err := Load("../../config/model-adapter-rules.json")
	if err != nil {
		t.Fatalf("Load example rules: %v", err)
	}
	if len(rules.Adapters) == 0 {
		t.Fatal("expected example adapters")
	}
	// MelBandRoformer 只能分离「人声(含演唱)/伴奏」，请求 voice 时必须声明
	// dialogue_only_input=true，否则网关返回 400 unsupported_separation_capability。
	var sep *Adapter
	for i := range rules.Adapters {
		if rules.Adapters[i].Slot == "separation" {
			sep = &rules.Adapters[i]
			break
		}
	}
	if sep == nil {
		t.Fatal("missing separation adapter")
	}
	if v, ok := sep.Request.Parameters["dialogue_only_input"].(bool); !ok || !v {
		t.Fatalf("separation dialogue_only_input must be true, got %#v", sep.Request.Parameters["dialogue_only_input"])
	}
	// separation 曾因未固定版本被网关解析到另一个缓存版本；规则必须锁定版本号。
	if !strings.Contains(sep.ModelID, ":") || strings.TrimSpace(sep.ModelRef) != strings.TrimSpace(sep.ModelID) {
		t.Fatalf("separation model must be version-pinned and match model_ref: id=%q ref=%q", sep.ModelID, sep.ModelRef)
	}
}

func TestValidateRejectsUnknownErrorTarget(t *testing.T) {
	rules := validRules(t)
	rules.Adapters[0].Errors["X"] = "CANCELLED"
	if err := rules.Validate(); err == nil {
		t.Fatal("expected unknown target error code")
	}
}

func TestValidateAcceptsDomainSlotKeys(t *testing.T) {
	rules := validRules(t)
	rules.Adapters[0].Slot = "voice-clone"
	if err := rules.Validate(); err != nil {
		t.Fatalf("voice-clone slot rejected: %v", err)
	}
	rules.Adapters[0].Slot = "subtitle-erase"
	if err := rules.Validate(); err != nil {
		t.Fatalf("subtitle-erase slot rejected: %v", err)
	}
}

func TestRegistryResolvesSlotAliases(t *testing.T) {
	rules := validRules(t)
	rules.Adapters[0].Aliases = []string{"tts"}
	registry := NewRegistry(rules)
	if len(registry.ListForSlot("tts")) != 1 {
		t.Fatalf("alias slot tts not resolved: %+v", registry.ListForSlot("tts"))
	}
}

func TestValidateRejectsAliasEqualToSlot(t *testing.T) {
	rules := validRules(t)
	rules.Adapters[0].Aliases = []string{rules.Adapters[0].Slot}
	if err := rules.Validate(); err == nil {
		t.Fatal("expected alias-equals-slot error")
	}
}

func TestValidateRejectsUnknownEndpointAndResponseType(t *testing.T) {
	rules := validRules(t)
	rules.Adapters[0].Endpoint = "nope"
	if err := rules.Validate(); err == nil {
		t.Fatal("expected unknown endpoint error")
	}
	rules = validRules(t)
	rules.Adapters[0].Response.Type = "nope"
	if err := rules.Validate(); err == nil {
		t.Fatal("expected unknown response type error")
	}
}
