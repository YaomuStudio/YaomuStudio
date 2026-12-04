package openai

import (
	"testing"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

func TestAdapterForSlotAppliesModelOverride(t *testing.T) {
	rules := modeladapter.Rules{Version: 1, Adapters: []modeladapter.Adapter{{
		ID: "translate.default", Slot: "translate", ModelID: "base-model", Endpoint: "chat",
	}}}
	reg := modeladapter.NewRegistry(rules)
	e := NewExecutor(nil, reg, WithModelResolver(func(slot string) string {
		if slot == "translate" {
			return "override-model"
		}
		return ""
	}))
	adapter, ok := e.adapterForSlot("translate")
	if !ok {
		t.Fatal("translate slot not found")
	}
	if adapter.ModelID != "override-model" {
		t.Fatalf("ModelID = %q, want override-model", adapter.ModelID)
	}
	// 无覆盖的槽位保持默认。
	if a, ok := e.adapterForSlot("translate"); !ok || a.ModelID == "base-model" {
		t.Fatalf("unexpected: ok=%v model=%q", ok, a.ModelID)
	}
}
