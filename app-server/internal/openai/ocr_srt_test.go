package openai

import (
	"strings"
	"testing"
)

func TestCueBuilderMergesConsecutiveFrames(t *testing.T) {
	builder := newCueBuilder(0.5)
	builder.add(0.0, "Hello", nil)
	builder.add(0.5, "Hello", nil)
	builder.add(1.0, "", nil)
	builder.add(1.5, "Hello", nil)
	builder.add(2.0, "World", nil)
	builder.finish()
	if len(builder.cues) != 2 {
		t.Fatalf("cues = %+v, want 2", builder.cues)
	}
	if builder.cues[0].text != "Hello" || builder.cues[0].start != 0 || builder.cues[0].end != 2.0 {
		t.Fatalf("cue[0] = %+v", builder.cues[0])
	}
	if builder.cues[1].text != "World" || builder.cues[1].start != 2.0 || builder.cues[1].end != 2.5 {
		t.Fatalf("cue[1] = %+v", builder.cues[1])
	}
}

func TestCueBuilderToleratesOneEmptyFrame(t *testing.T) {
	builder := newCueBuilder(0.5)
	builder.add(0.0, "A", nil)
	builder.add(0.5, "", nil)
	builder.add(1.0, "A", nil)
	builder.finish()
	if len(builder.cues) != 1 || builder.cues[0].end != 1.5 {
		t.Fatalf("cues = %+v", builder.cues)
	}
}

func TestCueKeyIgnoresSpacingAndCase(t *testing.T) {
	if cueKey("Hello  World") != cueKey("hello world") {
		t.Fatal("cueKey should ignore whitespace and case")
	}
}

func TestJoinOCRLinesDeduplicates(t *testing.T) {
	text := joinOCRLines([]OCRLine{{Text: " Line one "}, {Text: "Line one"}, {Text: "Line two"}})
	if text != "Line one\nLine two" {
		t.Fatalf("text = %q", text)
	}
}

func TestRenderOCRSRTKeepsMultilineText(t *testing.T) {
	cues := []subtitleCue{{start: 3661.234, end: 3662.5, text: "第一行\nSecond line"}}
	srt := renderOCRSRT(cues)
	if !strings.Contains(srt, "01:01:01,234 --> 01:01:02,500") {
		t.Fatalf("srt = %q", srt)
	}
	if !strings.Contains(srt, "第一行\nSecond line") {
		t.Fatalf("srt lost multiline text: %q", srt)
	}
}
