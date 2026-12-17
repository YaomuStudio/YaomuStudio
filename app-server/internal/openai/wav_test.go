package openai

import (
	"encoding/binary"
	"math"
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

// makeFloat32WAV 生成 IEEE float32（fmt=3）WAV，模拟分离模型输出的 voice.wav。
func makeFloat32WAV(t *testing.T, sampleRate, channels int, seconds float64) string {
	t.Helper()
	bits := 32
	blockAlign := channels * bits / 8
	byteRate := sampleRate * blockAlign
	frames := int(float64(sampleRate) * seconds)
	dataLen := frames * blockAlign
	pcm := make([]byte, dataLen)
	for i := 0; i+4 <= len(pcm); i += 4 {
		binary.LittleEndian.PutUint32(pcm[i:i+4], math.Float32bits(0.25))
	}

	out := make([]byte, 0, 56+dataLen)
	out = append(out, "RIFF"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(48+dataLen))
	out = append(out, "WAVE"...)
	out = append(out, "fmt "...)
	out = binary.LittleEndian.AppendUint32(out, 16)
	out = binary.LittleEndian.AppendUint16(out, 3) // IEEE float
	out = binary.LittleEndian.AppendUint16(out, uint16(channels))
	out = binary.LittleEndian.AppendUint32(out, uint32(sampleRate))
	out = binary.LittleEndian.AppendUint32(out, uint32(byteRate))
	out = binary.LittleEndian.AppendUint16(out, uint16(blockAlign))
	out = binary.LittleEndian.AppendUint16(out, uint16(bits))
	out = append(out, "fact"...)
	out = binary.LittleEndian.AppendUint32(out, 4)
	out = binary.LittleEndian.AppendUint32(out, uint32(frames))
	out = append(out, "data"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(dataLen))
	out = append(out, pcm...)

	path := filepath.Join(t.TempDir(), "ref-float.wav")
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

// 分离模型输出的 voice.wav 常是 IEEE float32；句级克隆必须能切片，不能
// 因为 fmt=3 在模型调用前就失败。
func TestSliceReferenceWAVFloat32(t *testing.T) {
	src := makeFloat32WAV(t, 16000, 2, 2.0) // 2 秒 = 32000 frames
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
	if channels != 2 || sampleRate != 16000 || bits != 16 {
		t.Fatalf("fmt = %d/%d/%d, want 2/16000/16", channels, sampleRate, bits)
	}
	frames := (pcmEnd - pcmStart) / int64(blockAlign)
	// 500ms..1000ms @16k = 8000 frames（双声道每帧 4 字节）。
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

func TestPadReferenceWAVToMin(t *testing.T) {
	// 0.4s 参考切片 → 补静音到 minReferenceMs（1.5s），保持 16k/单声道。
	src := makePCMWAV(t, 16000, 1, 0.4)
	if err := padReferenceWAVToMin(src, minReferenceMs); err != nil {
		t.Fatalf("padReferenceWAVToMin: %v", err)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	_, sampleRate, blockAlign, _, pcmStart, pcmEnd, err := parsePCMWAV(data)
	if err != nil {
		t.Fatalf("parsePCMWAV: %v", err)
	}
	gotFrames := int(pcmEnd-pcmStart) / blockAlign
	wantFrames := int(float64(sampleRate) * float64(minReferenceMs) / 1000.0)
	if gotFrames != wantFrames {
		t.Fatalf("frames = %d, want %d", gotFrames, wantFrames)
	}
}

func TestPadReferenceWAVToMinConvertsFloat32(t *testing.T) {
	src := makeFloat32WAV(t, 16000, 1, 0.4)
	if err := padReferenceWAVToMin(src, minReferenceMs); err != nil {
		t.Fatalf("padReferenceWAVToMin: %v", err)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	_, sampleRate, blockAlign, bits, pcmStart, pcmEnd, err := parsePCMWAV(data)
	if err != nil {
		t.Fatalf("parsePCMWAV: %v", err)
	}
	if bits != 16 {
		t.Fatalf("bits = %d, want 16 after float32 conversion", bits)
	}
	gotFrames := int(pcmEnd-pcmStart) / blockAlign
	wantFrames := int(float64(sampleRate) * float64(minReferenceMs) / 1000.0)
	if gotFrames != wantFrames {
		t.Fatalf("frames = %d, want %d", gotFrames, wantFrames)
	}
}

func TestPadReferenceWAVToMinNoopWhenLongEnough(t *testing.T) {
	src := makePCMWAV(t, 16000, 1, 2.0) // 2s 已超过 1.5s 下限
	before, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := padReferenceWAVToMin(src, minReferenceMs); err != nil {
		t.Fatalf("padReferenceWAVToMin: %v", err)
	}
	after, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != len(after) {
		t.Fatalf("long-enough WAV should be unchanged: %d -> %d", len(before), len(after))
	}
}
