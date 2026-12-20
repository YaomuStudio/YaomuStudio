package execadapter

import "testing"

func TestRequestCacheDirPayloadAndWSLTranslation(t *testing.T) {
	req := Request{
		Workspace:   "ws-1",
		ServerEpoch: 7,
		TaskID:      "task-1",
		StepID:      "step-1",
		Attempt:     1,
		Model:       ComponentRef{ID: "model", Digest: "sha256:m"},
		Adapter:     ComponentRef{ID: "subtitle_erase", Digest: "sha256:a"},
		Runtime:     ComponentRef{ID: "runtime", Digest: "sha256:r"},
		Params:      map[string]any{"positions": `C:\data\positions.json`},
		OutputDir:   `C:\data\work\task-1\attempt-1`,
		CacheDir:    `C:\data\work\task-1\cache`,
	}
	payload := req.Payload()
	if got, ok := payload["cache_dir"].(string); !ok || got != req.CacheDir {
		t.Fatalf("payload cache_dir = %#v, want %q", payload["cache_dir"], req.CacheDir)
	}
	wsl := translateRequestForWSL(req)
	if wsl.OutputDir != "/mnt/c/data/work/task-1/attempt-1" {
		t.Fatalf("wsl output_dir = %q", wsl.OutputDir)
	}
	if wsl.CacheDir != "/mnt/c/data/work/task-1/cache" {
		t.Fatalf("wsl cache_dir = %q", wsl.CacheDir)
	}
	if wsl.Params["positions"] != "/mnt/c/data/positions.json" {
		t.Fatalf("wsl params positions = %v", wsl.Params["positions"])
	}
}
