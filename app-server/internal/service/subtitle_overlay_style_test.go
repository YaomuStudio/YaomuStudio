package service

import "testing"

func TestSubtitleFontSizeForBurn(t *testing.T) {
	cases := []struct {
		name        string
		configured  float64
		fontHeight  int
		videoWidth  int
		videoHeight int
		want        int
	}{
		{name: "有原字幕按字高换算", fontHeight: 40, videoWidth: 720, videoHeight: 1280, want: 9},
		{name: "有原字幕-1080p", fontHeight: 54, videoWidth: 1920, videoHeight: 1080, want: 14},
		{name: "1080p基准绝对像素", configured: 64, videoWidth: 1920, videoHeight: 1080, want: 17},
		{name: "1080p基准在720p输出", configured: 64, videoWidth: 1280, videoHeight: 720, want: 17},
		{name: "缺省48按1080p基准", configured: 0, videoWidth: 1280, videoHeight: 720, want: 13},
		{name: "相对短边0.05", configured: 0.05, videoWidth: 1280, videoHeight: 720, want: 14},
		{name: "字高换算钳制下限", fontHeight: 1, videoWidth: 1920, videoHeight: 2000, want: 6},
		{name: "配置字号钳制上限", configured: 200, videoWidth: 1920, videoHeight: 1080, want: 53},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := subtitleFontSizeForBurn(tc.configured, tc.fontHeight, tc.videoWidth, tc.videoHeight); got != tc.want {
				t.Fatalf("subtitleFontSizeForBurn(%v,%d,%d,%d) = %d, want %d",
					tc.configured, tc.fontHeight, tc.videoWidth, tc.videoHeight, got, tc.want)
			}
		})
	}
}
