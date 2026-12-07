package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
)

func TestParseSRT(t *testing.T) {
	t.Run("bom crlf multiline and dot millis", func(t *testing.T) {
		raw := "\xEF\xBB\xBF1\r\n00:00:01,000 --> 00:00:02,500\r\nHello\r\nworld\r\n\r\n" +
			"2\r\n00:00:03.250 --> 00:00:04.000\r\nSecond\r\n"
		segments, err := parseSRT([]byte(raw))
		if err != nil {
			t.Fatalf("parseSRT: %v", err)
		}
		if len(segments) != 2 {
			t.Fatalf("segments = %d, want 2", len(segments))
		}
		if segments[0].StartMs != 1000 || segments[0].EndMs != 2500 {
			t.Errorf("first timing = %d..%d", segments[0].StartMs, segments[0].EndMs)
		}
		if segments[0].Text != "Hello\nworld" {
			t.Errorf("first text = %q", segments[0].Text)
		}
		if segments[1].StartMs != 3250 || segments[1].Text != "Second" {
			t.Errorf("second = %+v", segments[1])
		}
	})

	t.Run("index optional and trailing settings ignored", func(t *testing.T) {
		raw := "00:00:00,000 --> 00:00:01,000 position:50%\nCue\n"
		segments, err := parseSRT([]byte(raw))
		if err != nil {
			t.Fatalf("parseSRT: %v", err)
		}
		if len(segments) != 1 || segments[0].Text != "Cue" {
			t.Fatalf("segments = %+v", segments)
		}
	})

	t.Run("non-standard arrows and leading lines", func(t *testing.T) {
		for _, raw := range []string{
			"1\n00:00:01,000 -> 00:00:02,000\nA\n",
			"1\n00:00:01,000 → 00:00:02,000\nA\n",
			"1\n00:00:01,000 –> 00:00:02,000\nA\n",
			"note\n1\n00:00:01,000 --> 00:00:02,000\nA\n",
		} {
			segments, err := parseSRT([]byte(raw))
			if err != nil {
				t.Fatalf("parseSRT(%q): %v", raw, err)
			}
			if len(segments) != 1 || segments[0].StartMs != 1000 ||
				segments[0].EndMs != 2000 || strings.TrimSpace(segments[0].Text) != "A" {
				t.Fatalf("parseSRT(%q) = %+v", raw, segments)
			}
		}
	})

	t.Run("skips webvtt header and accepts mm:ss and odd separators", func(t *testing.T) {
		raw := "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nA\n\n" +
			"00:00:03,000 ~> 00:00:04,000\nB\n\n" +
			"01:05,000 ＞ 01:06,000\nC\n"
		segments, err := parseSRT([]byte(raw))
		if err != nil {
			t.Fatalf("parseSRT: %v", err)
		}
		if len(segments) != 3 {
			t.Fatalf("segments = %d, want 3: %+v", len(segments), segments)
		}
		if segments[0].StartMs != 1000 || segments[0].EndMs != 2000 || segments[0].Text != "A" {
			t.Fatalf("cue0 = %+v", segments[0])
		}
		if segments[1].StartMs != 3000 || segments[1].EndMs != 4000 || segments[1].Text != "B" {
			t.Fatalf("cue1 = %+v", segments[1])
		}
		if segments[2].StartMs != 65000 || segments[2].EndMs != 66000 || segments[2].Text != "C" {
			t.Fatalf("cue2 (MM:SS) = %+v", segments[2])
		}
	})

	t.Run("timestamps without milliseconds", func(t *testing.T) {
		raw := "1\n00:00:01 --> 00:00:02\nA\n\n2\n00:05 --> 00:06\nB\n"
		segments, err := parseSRT([]byte(raw))
		if err != nil {
			t.Fatalf("parseSRT: %v", err)
		}
		if len(segments) != 2 {
			t.Fatalf("segments = %d, want 2", len(segments))
		}
		if segments[0].StartMs != 1000 || segments[0].EndMs != 2000 || segments[0].Text != "A" {
			t.Fatalf("cue0 = %+v", segments[0])
		}
		if segments[1].StartMs != 5000 || segments[1].EndMs != 6000 || segments[1].Text != "B" {
			t.Fatalf("cue1 (MM:SS no ms) = %+v", segments[1])
		}
	})

	t.Run("no-cues hint carries structure", func(t *testing.T) {
		_, err := parseSRT([]byte("hello\nworld\n"))
		if err == nil {
			t.Fatal("expected error")
		}
		if !strings.Contains(err.Error(), "has_arrow=false") || !strings.Contains(err.Error(), "lines=2") ||
			!strings.Contains(err.Error(), `sample="hello"`) {
			t.Fatalf("hint missing structure/first-line sample: %v", err)
		}
	})

	invalid := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"no cues", "\n\n  \n"},
		{"missing arrow", "1\n00:00:01,000\nText\n"},
		{"end before start", "1\n00:00:02,000 --> 00:00:01,000\nText\n"},
		{"overlap", "1\n00:00:01,000 --> 00:00:03,000\nA\n\n2\n00:00:02,000 --> 00:00:04,000\nB\n"},
		{"bad milliseconds", "1\n00:00:01,1234 --> 00:00:02,000\nText\n"},
		{"bad minutes", "1\n00:60:01,000 --> 00:01:02,000\nText\n"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseSRT([]byte(tc.raw)); !errors.Is(err, domain.ErrInvalidRequest) {
				t.Fatalf("parseSRT error = %v, want ErrInvalidRequest", err)
			}
		})
	}

	t.Run("oversized input rejected", func(t *testing.T) {
		raw := strings.Repeat("x", maxSubtitleBytes+1)
		if _, err := parseSRT([]byte(raw)); !errors.Is(err, domain.ErrInvalidRequest) {
			t.Fatalf("parseSRT error = %v, want ErrInvalidRequest", err)
		}
	})
}
