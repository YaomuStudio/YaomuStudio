package openai

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// sliceReferenceWAV 按 [startMs, endMs] 从 WAV 切出参考音频片段。
// 语义对齐 runner/src/yaomustudio_runner/omnivoice_serve.py slice_reference_wav：
// 时间窗按帧边界取整。PCM 源保持原采样参数；分离模型常见的 IEEE float32
// WAV（fmt=3）在切片时转成 16-bit PCM，避免网关/后续解析拒绝非 PCM 参考。
func sliceReferenceWAV(src, dst string, startMs, endMs int64) error {
	if startMs < 0 || endMs <= startMs {
		return fmt.Errorf("openai: reference time window invalid")
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("openai: read reference audio: %w", err)
	}
	info, err := parseWAVInfo(data)
	if err != nil {
		return err
	}
	byteRate := int64(info.sampleRate * info.blockAlign)
	startByte := startMs * byteRate / 1000
	endByte := endMs * byteRate / 1000
	startByte -= startByte % int64(info.blockAlign)
	endByte -= endByte % int64(info.blockAlign)
	pcmLen := info.pcmEnd - info.pcmStart
	startByte = clamp64(startByte, 0, pcmLen)
	endByte = clamp64(endByte, startByte+int64(info.blockAlign), pcmLen)
	if endByte <= startByte {
		return fmt.Errorf("openai: reference audio slice empty")
	}
	slice := data[info.pcmStart+startByte : info.pcmStart+endByte]

	var out []byte
	switch info.format {
	case 1:
		// 重写同参数 WAV（RIFF + fmt + data）。
		out = encodeWAV(info.channels, info.sampleRate, info.blockAlign, info.bitsPerSample, slice)
	case 3:
		if info.bitsPerSample != 32 {
			return fmt.Errorf("openai: unsupported float WAV sample width %d", info.bitsPerSample)
		}
		out = encodeWAV(info.channels, info.sampleRate, info.channels*2, 16, float32ToPCM16(slice))
	default:
		return fmt.Errorf("openai: unsupported reference WAV format %d", info.format)
	}

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("openai: create reference slice dir: %w", err)
	}
	if err := os.WriteFile(dst, out, 0o600); err != nil {
		return fmt.Errorf("openai: write reference slice: %w", err)
	}
	return nil
}

// encodeWAV 按给定布局写 PCM WAV（fmt=1）。
func encodeWAV(channels, sampleRate, blockAlign, bitsPerSample int, pcm []byte) []byte {
	byteRate := sampleRate * blockAlign
	out := make([]byte, 0, 44+len(pcm))
	out = append(out, "RIFF"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(36+len(pcm)))
	out = append(out, "WAVE"...)
	out = append(out, "fmt "...)
	out = binary.LittleEndian.AppendUint32(out, 16)
	out = binary.LittleEndian.AppendUint16(out, 1) // PCM
	out = binary.LittleEndian.AppendUint16(out, uint16(channels))
	out = binary.LittleEndian.AppendUint32(out, uint32(sampleRate))
	out = binary.LittleEndian.AppendUint32(out, uint32(byteRate))
	out = binary.LittleEndian.AppendUint16(out, uint16(blockAlign))
	out = binary.LittleEndian.AppendUint16(out, uint16(bitsPerSample))
	out = append(out, "data"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(pcm)))
	out = append(out, pcm...)
	return out
}

// float32ToPCM16 把小端 IEEE float32 采样转成 16-bit PCM；NaN 按静音处理并限幅。
func float32ToPCM16(raw []byte) []byte {
	out := make([]byte, 0, len(raw)/2)
	for i := 0; i+4 <= len(raw); i += 4 {
		f := math.Float32frombits(binary.LittleEndian.Uint32(raw[i : i+4]))
		switch {
		case math.IsNaN(float64(f)):
			f = 0
		case f > 1:
			f = 1
		case f < -1:
			f = -1
		}
		out = binary.LittleEndian.AppendUint16(out, uint16(int16(math.Round(float64(f)*32767))))
	}
	return out
}

// minReferenceMs 是单句参考切片的最小长度：网关 OmniVoice 对极短参考会返回 500，
// 把单句切片补静音到这个下限即可，绝不放宽成“整轨参考”（那会让单句也发几分钟音频）。
const minReferenceMs int64 = 1500

// padReferenceWAVToMin 把参考 WAV 补静音到至少 minMs（保持采样率/声道不变）。
// PCM 源保持原参数；float32 源统一转成 16-bit PCM，避免补静音时写出错误的
// fmt 标记。用有界的单句参考替代“整轨参考”来规避网关对极短参考的 500。
func padReferenceWAVToMin(path string, minMs int64) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	info, err := parseWAVInfo(data)
	if err != nil {
		return err
	}
	channels := info.channels
	sampleRate := info.sampleRate
	blockAlign := info.blockAlign
	bitsPerSample := info.bitsPerSample
	var pcm []byte
	switch info.format {
	case 1:
		pcm = data[info.pcmStart:info.pcmEnd]
	case 3:
		if info.bitsPerSample != 32 {
			return fmt.Errorf("openai: unsupported float WAV sample width %d", info.bitsPerSample)
		}
		bitsPerSample = 16
		blockAlign = channels * 2
		pcm = float32ToPCM16(data[info.pcmStart:info.pcmEnd])
	default:
		return fmt.Errorf("openai: reference audio must be PCM WAV")
	}
	byteRate := int64(sampleRate * blockAlign)
	target := minMs * byteRate / 1000
	if rem := target % int64(blockAlign); rem != 0 {
		target += int64(blockAlign) - rem
	}
	cur := int64(len(pcm))
	if cur >= target {
		if info.format == 1 {
			// 已满足长度，保持原文件不变。
			return nil
		}
		return os.WriteFile(path, encodeWAV(channels, sampleRate, blockAlign, bitsPerSample, pcm), 0o600)
	}
	pad := target - cur
	padded := make([]byte, int(cur+pad))
	copy(padded, pcm)
	return os.WriteFile(path, encodeWAV(channels, sampleRate, blockAlign, bitsPerSample, padded), 0o600)
}

// wavInfo 是从 RIFF/WAVE 头解析出的音频布局。
type wavInfo struct {
	format        int
	channels      int
	sampleRate    int
	blockAlign    int
	bitsPerSample int
	pcmStart      int64
	pcmEnd        int64
}

// parseWAVInfo 解析 WAV 头；format 1（PCM）与 3（IEEE float）由调用方按需处理。
func parseWAVInfo(data []byte) (wavInfo, error) {
	var info wavInfo
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return wavInfo{}, fmt.Errorf("openai: reference audio is not a WAV file")
	}
	offset := 12
	var fmtFound bool
	var bitsPerSampleU16 uint16
	var byteRate uint32
	var blockAlignU16 uint16
	for offset+8 <= len(data) {
		chunkID := string(data[offset : offset+4])
		size := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		body := offset + 8
		if body+size > len(data) {
			return wavInfo{}, fmt.Errorf("openai: WAV chunk out of range")
		}
		switch chunkID {
		case "fmt ":
			if size < 16 {
				return wavInfo{}, fmt.Errorf("openai: WAV fmt chunk too short")
			}
			info.format = int(binary.LittleEndian.Uint16(data[body : body+2]))
			info.channels = int(binary.LittleEndian.Uint16(data[body+2 : body+4]))
			info.sampleRate = int(binary.LittleEndian.Uint32(data[body+4 : body+8]))
			byteRate = binary.LittleEndian.Uint32(data[body+8 : body+12])
			blockAlignU16 = binary.LittleEndian.Uint16(data[body+12 : body+14])
			bitsPerSampleU16 = binary.LittleEndian.Uint16(data[body+14 : body+16])
			fmtFound = true
		case "data":
			info.pcmStart = int64(body)
			info.pcmEnd = int64(body + size)
		}
		offset = body + size
		if size%2 == 1 {
			offset++
		}
	}
	if !fmtFound || info.channels < 1 || info.sampleRate < 1 {
		return wavInfo{}, fmt.Errorf("openai: WAV fmt missing or invalid")
	}
	info.blockAlign = int(blockAlignU16)
	info.bitsPerSample = int(bitsPerSampleU16)
	if info.blockAlign < 1 {
		info.blockAlign = info.channels * info.bitsPerSample / 8
	}
	if info.blockAlign < 1 || byteRate == 0 || info.bitsPerSample < 1 {
		return wavInfo{}, fmt.Errorf("openai: WAV block align invalid")
	}
	if info.pcmEnd <= info.pcmStart {
		return wavInfo{}, fmt.Errorf("openai: WAV data chunk missing")
	}
	return info, nil
}

// parsePCMWAV 解析 PCM WAV，返回 channels、sampleRate、blockAlign、bitsPerSample 与 data 区间。
func parsePCMWAV(data []byte) (channels, sampleRate, blockAlign, bitsPerSample int, pcmStart, pcmEnd int64, err error) {
	info, err := parseWAVInfo(data)
	if err != nil {
		return 0, 0, 0, 0, 0, 0, err
	}
	if info.format != 1 {
		return 0, 0, 0, 0, 0, 0, fmt.Errorf("openai: reference audio must be PCM WAV")
	}
	return info.channels, info.sampleRate, info.blockAlign, info.bitsPerSample, info.pcmStart, info.pcmEnd, nil
}

func clamp64(v, lo, hi int64) int64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// sliceReferenceAudio 按 [startMs, endMs] 切出参考音频并落成 WAV。
// WAV 走纯 Go 切片；其他格式用 ffmpeg 转成 PCM WAV 切片。
func sliceReferenceAudio(ctx context.Context, src, dst string, startMs, endMs int64) error {
	if isWAVFile(src) {
		return sliceReferenceWAV(src, dst, startMs, endMs)
	}
	return ffmpegSlice(ctx, src, dst, startMs, endMs)
}

func isLikelyAudioFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".wav", ".mp3", ".flac", ".m4a", ".aac", ".ogg", ".opus", ".aiff", ".aif":
		return true
	default:
		return isWAVFile(path)
	}
}

func isWAVFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	header := make([]byte, 12)
	if _, err := f.Read(header); err != nil {
		return false
	}
	return string(header[0:4]) == "RIFF" && string(header[8:12]) == "WAVE"
}

// extractAudio 把视频/任意媒体中的音轨转成 16-bit PCM WAV，供 OmniVoice
// 在“整段参考”回退时使用。直接传视频给 reference_audio 会被网关判定不可解码。
func extractAudio(ctx context.Context, src, dst string) error {
	binary := strings.TrimSpace(os.Getenv("FFMPEG_BIN"))
	if binary == "" {
		found, err := exec.LookPath("ffmpeg")
		if err != nil || found == "" {
			return fmt.Errorf("openai: ffmpeg unavailable for reference conversion")
		}
		binary = found
	}
	cmd := exec.CommandContext(ctx, binary,
		"-y",
		"-i", src,
		"-vn",
		"-c:a", "pcm_s16le",
		dst,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("openai: ffmpeg extract audio failed: %v", err)
	} else if len(output) == 0 && !fileExists(dst) {
		return fmt.Errorf("openai: ffmpeg extract audio produced no output")
	}
	return nil
}

func ffmpegSlice(ctx context.Context, src, dst string, startMs, endMs int64) error {
	binary := strings.TrimSpace(os.Getenv("FFMPEG_BIN"))
	if binary == "" {
		found, err := exec.LookPath("ffmpeg")
		if err != nil || found == "" {
			return fmt.Errorf("openai: ffmpeg unavailable for reference conversion")
		}
		binary = found
	}
	start := float64(startMs) / 1000.0
	end := float64(endMs) / 1000.0
	cmd := exec.CommandContext(ctx, binary,
		"-y",
		"-ss", strconv.FormatFloat(start, 'f', 3, 64),
		"-to", strconv.FormatFloat(end, 'f', 3, 64),
		"-i", src,
		"-c:a", "pcm_s16le",
		dst,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("openai: ffmpeg slice failed: %v", err)
	} else if len(output) == 0 && !fileExists(dst) {
		return fmt.Errorf("openai: ffmpeg slice produced no output")
	}
	return nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// cloneSpeedMin/Max 是时长动态调整的舒适变速区间（对齐旧 voice-clone.py 的
// MIN_SPEED/MAX_SPEED：0.80–1.35x）。
const (
	cloneSpeedMin = 0.80
	cloneSpeedMax = 1.35
)

// stretchAudioToDuration 把一段 PCM WAV 音频按目标时长伸缩后写入 dst。
//
// 伸缩系数 = 原始时长 / 目标时长，钳制在 [0.80, 1.35]。钳制后可能无法精确命中
// 目标时长（这是「按规则伸缩」的预期：宁可保留自然语速，也不过度变速），由时间轴
// 后移兜底。使用 ffmpeg atempo（保持音高）。
func stretchAudioToDuration(ctx context.Context, audio []byte, targetMs int64, dst string) error {
	if targetMs <= 0 {
		return fmt.Errorf("openai: invalid target duration")
	}
	_, sampleRate, blockAlign, _, pcmStart, pcmEnd, err := parsePCMWAV(audio)
	if err != nil {
		return err
	}
	byteRate := sampleRate * blockAlign
	if byteRate <= 0 {
		return fmt.Errorf("openai: invalid wav header")
	}
	srcMs := int64(pcmEnd-pcmStart) * 1000 / int64(byteRate)
	if srcMs <= 0 {
		return fmt.Errorf("openai: empty audio")
	}
	ratio := float64(srcMs) / float64(targetMs)
	if ratio > cloneSpeedMax {
		ratio = cloneSpeedMax
	}
	if ratio < cloneSpeedMin {
		ratio = cloneSpeedMin
	}
	binary, err := ffmpegBinary()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("openai: create audio dir: %w", err)
	}
	cmd := exec.CommandContext(ctx, binary,
		"-y", "-i", "pipe:0",
		"-af", fmt.Sprintf("atempo=%.6f", ratio),
		"-c:a", "pcm_s16le", dst,
	)
	cmd.Stdin = bytes.NewReader(audio)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("openai: ffmpeg stretch failed: %v: %s", err, strings.TrimSpace(string(output)))
	}
	if !fileExists(dst) {
		return fmt.Errorf("openai: ffmpeg produced no audio")
	}
	return nil
}

// ffmpegBinary 返回可用的 ffmpeg 可执行文件路径（优先 FFMPEG_BIN）。
func ffmpegBinary() (string, error) {
	if binary := strings.TrimSpace(os.Getenv("FFMPEG_BIN")); binary != "" {
		return binary, nil
	}
	found, err := exec.LookPath("ffmpeg")
	if err != nil || found == "" {
		return "", fmt.Errorf("openai: ffmpeg unavailable for audio conversion")
	}
	return found, nil
}

// ensureAudioWAV 把网关不支持的媒体输入（如 mp4）转成 PCM WAV。
//
// ASR / 分离的网关端点只接受 wav/flac/ogg/mp3；视频输入必须先抽音频。
// 已经是 .wav 的输入原样复用（不重复转码，模型侧自行重采样）。
// sampleRate/channels <= 0 时沿用源参数；输出到 dstDir/prefix.wav。
func ensureAudioWAV(ctx context.Context, src, dstDir, prefix string, sampleRate, channels int) (string, error) {
	if strings.TrimSpace(src) == "" {
		return "", fmt.Errorf("openai: empty audio input")
	}
	if strings.EqualFold(filepath.Ext(src), ".wav") {
		return src, nil
	}
	binary, err := ffmpegBinary()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return "", fmt.Errorf("openai: create audio dir: %w", err)
	}
	out := filepath.Join(dstDir, prefix+".wav")
	args := []string{"-y", "-i", src, "-vn", "-c:a", "pcm_s16le"}
	if sampleRate > 0 {
		args = append(args, "-ar", strconv.Itoa(sampleRate))
	}
	if channels > 0 {
		args = append(args, "-ac", strconv.Itoa(channels))
	}
	args = append(args, out)
	cmd := exec.CommandContext(ctx, binary, args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("openai: ffmpeg audio conversion failed: %v: %s", err, strings.TrimSpace(string(output)))
	}
	if !fileExists(out) {
		return "", fmt.Errorf("openai: ffmpeg produced no audio")
	}
	return out, nil
}
