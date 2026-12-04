package service

import (
	"bytes"
	"encoding/binary"
	"testing"
	"unicode/utf16"
)

// Windows 导出的 UTF-16（带 BOM）字幕应能正常解析（`-->` 不被 NUL 拆开）。
func TestParseSRTUTF16Encoded(t *testing.T) {
	srt := "1\r\n00:00:00,000 --> 00:00:01,000\r\n你好，世界\r\n\r\n2\r\n00:00:01,000 --> 00:00:02,000\r\nสวัสดี\r\n"
	cases := []struct {
		name  string
		bom   []byte
		order binary.ByteOrder
	}{
		{"utf16le", []byte{0xFF, 0xFE}, binary.LittleEndian},
		{"utf16be", []byte{0xFE, 0xFF}, binary.BigEndian},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			buf.Write(tc.bom)
			for _, unit := range utf16.Encode([]rune(srt)) {
				if err := binary.Write(&buf, tc.order, unit); err != nil {
					t.Fatal(err)
				}
			}
			segments, err := parseSRT(buf.Bytes())
			if err != nil {
				t.Fatalf("parseSRT: %v", err)
			}
			if len(segments) != 2 {
				t.Fatalf("got %d segments, want 2", len(segments))
			}
			if segments[0].Text != "你好，世界" || segments[1].Text != "สวัสดี" {
				t.Fatalf("unexpected text: %+v", segments)
			}
		})
	}
}
