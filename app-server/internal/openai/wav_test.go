package openai

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// makePCMWAV 生成单声道 16-bit PCM WAV。
func makePCMWAV(t *testing.T, sampleRate, channels int, seconds float64) string {
	t.Helper()
	bits := 16
	blockAlign := channels * bits / 8
	byteRate := sampleRate * blockAlign
	frames := int(float64(sampleRate) * seconds)
	dataLen := frames * blockAlign
	pcm := make([]byte, dataLen)

	out := make([]byte, 0, 44+dataLen)
	out = append(out, "RIFF"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(36+dataLen))
	out = append(out, "WAVE"...)
	out = append(out, "fmt "...)
	out = binary.LittleEndian.AppendUint32(out, 16)
	out = binary.LittleEndian.AppendUint16(out, 1)
	out = binary.LittleEndian.AppendUint16(out, uint16(channels))
	out = binary.LittleEndian.AppendUint32(out, uint32(sampleRate))
	out = binary.LittleEndian.AppendUint32(out, uint32(byteRate))
	out = binary.LittleEndian.AppendUint16(out, uint16(blockAlign))
	out = binary.LittleEndian.AppendUint16(out, uint16(bits))
	out = append(out, "data"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(dataLen))
	out = append(out, pcm...)

	path := filepath.Join(t.TempDir(), "ref.wav")
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSliceReferenceWAV(t *testing.T) {
	src := makePCMWAV(t, 16000, 1, 2.0) // 2 秒 = 32000 frames
	dst := filepath.Join(t.TempDir(), "slice.wav")

	if err := sliceReferenceWAV(src, dst, 500, 1000); err != nil {
		t.Fatalf("sliceReferenceWAV: %v", err)
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	channels, sampleRate, blockAlign, bits, pcmStart, pcmEnd, err := parsePCMWAV(data)
	if err != nil {
		t.Fatalf("parsePCMWAV: %v", err)
	}
	if channels != 1 || sampleRate != 16000 || bits != 16 {
		t.Fatalf("fmt = %d/%d/%d", channels, sampleRate, bits)
	}
	_ = blockAlign
	frames := (pcmEnd - pcmStart) / 2 // 16-bit mono → 2 bytes/frame
	// 500ms..1000ms @16k = 8000 frames
	if frames != 8000 {
		t.Fatalf("frames = %d, want 8000", frames)
	}
}

func TestSliceReferenceWAVRejectsNonWAV(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "ref.bin")
	_ = os.WriteFile(src, []byte("not a wav"), 0o600)
	if err := sliceReferenceWAV(src, filepath.Join(dir, "out.wav"), 0, 1000); err == nil {
		t.Fatal("expected error for non-WAV")
	}
}
