package service

import "testing"

func TestSubtitleFontSizeForBurn(t *testing.T) {
	cases := []struct {
		name        string
		configured  float64
		fontHeight  int
		videoHeight int
		want        int
	}{
		{name: "有原字幕按字高换算", configured: 0, fontHeight: 40, videoHeight: 1280, want: 9},
		{name: "有原字幕-1080p", configured: 0, fontHeight: 54, videoHeight: 1080, want: 14},
		{name: "无原字幕用配置字号", configured: 64, fontHeight: 0, videoHeight: 1280, want: 64},
		{name: "无原字幕缺省48", configured: 0, fontHeight: 0, videoHeight: 720, want: 48},
		{name: "字高换算钳制下限", configured: 0, fontHeight: 1, videoHeight: 2000, want: 6},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := subtitleFontSizeForBurn(tc.configured, tc.fontHeight, tc.videoHeight); got != tc.want {
				t.Fatalf("subtitleFontSizeForBurn(%v,%d,%d) = %d, want %d",
					tc.configured, tc.fontHeight, tc.videoHeight, got, tc.want)
			}
		})
	}
}
