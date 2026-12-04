package modeloverride

import (
	"path/filepath"
	"testing"
)

func TestStoreSetGetDeleteAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model-overrides.json")
	s := New(path)

	if got := s.Get("translate"); got != "" {
		t.Fatalf("fresh get = %q, want empty", got)
	}
	if changed, err := s.Set("translate", "Tencent-Hunyuan/Hy-MT2-1.8B"); err != nil || !changed {
		t.Fatalf("set: changed=%v err=%v", changed, err)
	}
	if got := s.Get("translate"); got != "Tencent-Hunyuan/Hy-MT2-1.8B" {
		t.Fatalf("get after set = %q", got)
	}

	// 重新加载应读到已持久化的值。
	reloaded := New(path)
	if got := reloaded.Get("translate"); got != "Tencent-Hunyuan/Hy-MT2-1.8B" {
		t.Fatalf("reload get = %q", got)
	}

	// 空串表示清除（恢复默认）。
	if changed, err := reloaded.Set("translate", ""); err != nil || !changed {
		t.Fatalf("delete: changed=%v err=%v", changed, err)
	}
	if got := New(path).Get("translate"); got != "" {
		t.Fatalf("after delete persisted get = %q, want empty", got)
	}
}

func TestStoreSetIdempotent(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "x.json"))
	if _, err := s.Set("asr", "m1"); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.Set("asr", "m1"); err != nil || changed {
		t.Fatalf("repeat set changed=%v err=%v, want unchanged", changed, err)
	}
}
