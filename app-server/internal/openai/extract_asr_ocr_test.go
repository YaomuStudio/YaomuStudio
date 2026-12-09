package openai

import (
	"testing"
)

const testOCRCoarse = `1
00:00:00,000 --> 00:00:01,000
穿越修仙世界

2
00:00:01,000 --> 00:00:03,000
八十年了

3
00:00:03,000 --> 00:00:04,000
我做的了AK

4
00:00:04,000 --> 00:00:05,000
搓的出坦克
`

const testASRCoarse = `1
00:00:00,000 --> 00:00:05,000
穿越修仙世界八十年了，我做得了 A K，做得出坦克。
`

func TestMergeOCRWithASRKeepsOCRSegmentationForCoarseASR(t *testing.T) {
	merged := mergeOCRWithASR(testOCRCoarse, testASRCoarse)
	cues := parseSRTCues(merged)
	if len(cues) != 4 {
		t.Fatalf("cues = %d, want 4: %s", len(cues), merged)
	}
	want := []string{"穿越修仙世界", "八十年了", "我做的了AK", "搓的出坦克"}
	for i, cue := range cues {
		if cue.text != want[i] {
			t.Fatalf("cue %d = %q, want %q (merged=%s)", i, cue.text, want[i], merged)
		}
	}
}

func TestMergeOCRWithASRCorrectsAlignedCue(t *testing.T) {
	ocr := "1\n00:00:00,000 --> 00:00:01,000\n我做的了AK\n"
	asr := "1\n00:00:00,000 --> 00:00:01,000\n我做得了AK\n"
	merged := mergeOCRWithASR(ocr, asr)
	cues := parseSRTCues(merged)
	if len(cues) != 1 || cues[0].text != "我做得了AK" {
		t.Fatalf("merged = %s, cues = %+v", merged, cues)
	}
}
