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
		{name: "异常原字幕字高回退缺省48", configured: 0, fontHeight: 692, videoWidth: 720, videoHeight: 1280, want: 13},
		{name: "异常原字幕字高回退配置字号", configured: 64, fontHeight: 666, videoWidth: 1080, videoHeight: 1890, want: 17},
		{name: "竖屏原字幕单行字高", fontHeight: 34, videoWidth: 720, videoHeight: 1280, want: 8},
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

func TestSubtitleStyleLengthForPlayRes(t *testing.T) {
	if got := styleLengthForPlayRes(2, 8, 288); got != 0.53 {
		t.Fatalf("2px 1080p outline at PlayRes 288 = %v, want 0.53", got)
	}
	if got := styleLengthForPlayRes(2, 48, 1080); got != 2 {
		t.Fatalf("2px 1080p outline at PlayRes 1080 = %v, want 2", got)
	}
	if got := styleLengthForPlayRes(0.1, 10, 288); got != 1 {
		t.Fatalf("relative outline = %v, want 1", got)
	}
	if got := styleLengthForPlayRes(0, 10, 288); got != 0 {
		t.Fatalf("zero outline = %v, want 0", got)
	}
}

func TestOCRSubtitleFontSummaryRejectsHistoricalBadHeight(t *testing.T) {
	if plausibleOCRSubtitleFontHeight(692, 720, 1280) {
		t.Fatalf("692px font height on 720x1280 must be rejected")
	}
	if plausibleOCRSubtitleFontHeight(34, 720, 1280) != true {
		t.Fatalf("34px font height on 720x1280 should be accepted")
	}
	// 多行并集 bbox=680 不能直接当字高；逐框高度 21/34 的中位数是 28。
	positions := []byte(`[{"bbox":[10,10,200,690],"boxes":[[10,10,200,31],[10,100,200,134]]}]`)
	heights := subtitlePositionBoxHeights(positions)
	if got := medianPositiveInt(heights); got != 28 {
		t.Fatalf("median box height = %d, want 28 (boxes: %v)", got, heights)
	}
}
