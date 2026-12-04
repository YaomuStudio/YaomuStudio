package service

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeloverride"
)

func TestServiceSetSlotModel(t *testing.T) {
	store := modeloverride.New(filepath.Join(t.TempDir(), "o.json"))
	def := ModelSlot{Slot: "translate", ModelID: "Tencent-Hunyuan/Hy-MT2-1.8B", ModelRef: "Tencent-Hunyuan/Hy-MT2-1.8B"}
	svc := &Service{modelSlots: []ModelSlot{def}, modelOverrides: store}

	if id, _ := svc.effectiveModel(def); id != "Tencent-Hunyuan/Hy-MT2-1.8B" {
		t.Fatalf("default effective = %q", id)
	}
	view, err := svc.SetSlotModel(context.Background(), "translate", "Tencent-Hunyuan/Hy-MT2-7B")
	if err != nil {
		t.Fatal(err)
	}
	if view.ModelOverride != "Tencent-Hunyuan/Hy-MT2-7B" || view.ModelID != "Tencent-Hunyuan/Hy-MT2-7B" {
		t.Fatalf("after override: override=%q model=%q", view.ModelOverride, view.ModelID)
	}
	if run := store.Get("translate"); run != "Tencent-Hunyuan/Hy-MT2-7B" {
		t.Fatalf("persisted = %q", run)
	}
	// 空串恢复默认。
	view, err = svc.SetSlotModel(context.Background(), "translate", "")
	if err != nil {
		t.Fatal(err)
	}
	if view.ModelOverride != "" || view.ModelID != "Tencent-Hunyuan/Hy-MT2-1.8B" {
		t.Fatalf("after revert: override=%q model=%q", view.ModelOverride, view.ModelID)
	}
	if _, err := svc.SetSlotModel(context.Background(), "nope", "x"); err != ErrModelSlotUnknown {
		t.Fatalf("unknown slot err = %v", err)
	}
}
