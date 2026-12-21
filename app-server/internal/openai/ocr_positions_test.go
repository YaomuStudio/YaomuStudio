package openai

import "testing"

func TestBuildOCRPositionsUsesMedianBoxHeight(t *testing.T) {
	cues := []subtitleCue{
		{
			text:  "top notice\nline one",
			start: 0,
			end:   2,
			boxes: [][4]int{
				{10, 10, 200, 30},     // 单行 20px
				{10, 1000, 200, 1040}, // 单行 40px；本 cue 中位 30
			},
		},
		{
			text:  "line two",
			start: 2,
			end:   4,
			boxes: [][4]int{{10, 1000, 200, 1042}}, // 42px
		},
		{
			text:  "line three",
			start: 4,
			end:   6,
			boxes: [][4]int{{10, 1000, 200, 1052}}, // 52px
		},
	}
	_, summary, ok := buildOCRPositions(cues, ocrVideoMeta{Width: 720, Height: 1280, FPS: 30})
	if !ok {
		t.Fatal("buildOCRPositions returned not ok")
	}
	if summary.FontHeight != 42 {
		t.Fatalf("font_height = %d, want 42 (cue medians 30,42,52)", summary.FontHeight)
	}
}
