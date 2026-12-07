package execadapter

import "testing"

func TestWindowsToWSL(t *testing.T) {
	cases := map[string]string{
		`C:\Users\admin\video.mp4`: "/mnt/c/Users/admin/video.mp4",
		`c:/Users/admin/video.mp4`: "/mnt/c/Users/admin/video.mp4",
		`D:\`:                      "/mnt/d",
		`/mnt/c/already`:           "/mnt/c/already",
		`relative\file.mp4`:        "relative/file.mp4",
	}
	for input, want := range cases {
		if got := WindowsToWSL(input); got != want {
			t.Fatalf("WindowsToWSL(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestWSLToWindows(t *testing.T) {
	cases := map[string]string{
		"/mnt/c/Users/admin/video.mp4": `C:\Users\admin\video.mp4`,
		"/mnt/d":                       `D:\`,
		"/mnt/c":                       `C:\`,
		"/home/admin/video.mp4":        "/home/admin/video.mp4",
	}
	for input, want := range cases {
		if got := WSLToWindows(input); got != want {
			t.Fatalf("WSLToWindows(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestTranslateRequestForWSL(t *testing.T) {
	req := Request{
		OutputDir: `C:\data\work\task\attempt-1`,
		Params: map[string]any{
			"input":              `C:\data\input\video.mp4`,
			"positions":          `C:\data\input\srt_positions.json`,
			"subtitle_positions": `C:\data\input\subtitle_positions.json`,
			"nested":             []any{`D:\data\other.json`},
			"language":           "chinese",
		},
	}
	got := translateRequestForWSL(req)
	if got.OutputDir != "/mnt/c/data/work/task/attempt-1" {
		t.Fatalf("output dir = %q", got.OutputDir)
	}
	if got.Params["input"] != "/mnt/c/data/input/video.mp4" {
		t.Fatalf("input = %v", got.Params["input"])
	}
	if got.Params["positions"] != "/mnt/c/data/input/srt_positions.json" {
		t.Fatalf("positions = %v", got.Params["positions"])
	}
	if got.Params["subtitle_positions"] != "/mnt/c/data/input/subtitle_positions.json" {
		t.Fatalf("subtitle_positions = %v", got.Params["subtitle_positions"])
	}
	nested := got.Params["nested"].([]any)
	if nested[0] != "/mnt/d/data/other.json" {
		t.Fatalf("nested = %v", nested)
	}
	if got.Params["language"] != "chinese" {
		t.Fatalf("language = %v", got.Params["language"])
	}
}

func TestTranslateResultFromWSL(t *testing.T) {
	got := translateResultFromWSL(Result{OutputDir: "/mnt/c/data/work/task/attempt-1"})
	if got.OutputDir != `C:\data\work\task\attempt-1` {
		t.Fatalf("output dir = %q", got.OutputDir)
	}
}
