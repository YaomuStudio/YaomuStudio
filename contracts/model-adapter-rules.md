# 模型适配规则契约 v1

状态：设计基线，规则内容待模型方提供后填入。说明 YaomuStudio 侧如何描述“业务 ↔ OpenAI 请求”的模型适配规则。

## 1. 定位

- FlashCLI 提供通用 OpenAI 网关（传输、模型执行）。
- YaomuStudio 通过规则文件描述每个模型/槽位如何构造请求、解析响应、限制资源、映射错误。
- 规则是数据，不是代码；新增模型通常只增删规则，不改通用传输层。

## 2. 规则结构

```json
{
  "version": 1,
  "adapters": [
    {
      "id": "asr.default",
      "slot": "asr",
      "model_id": "model-id",
      "capabilities": ["transcription"],
      "endpoint": "audio_transcription",
      "request": { },
      "response": { },
      "limits": { },
      "errors": { }
    }
  ]
}
```

## 3. 字段说明

| 字段 | 说明 |
|---|---|
| `version` | 规则格式版本，当前为 1 |
| `adapters[].id` | 适配器唯一标识 |
| `adapters[].slot` | 业务槽位：asr / translate / tts / voice-clone / subtitle-erase / separation / ocr |
| `adapters[].aliases` | 该适配器额外覆盖的槽位（如 voice-clone 别名 tts） |
| `adapters[].model_id` | FlashCLI `/v1/models` 返回的真实模型 ID（规则唯一主键） |
| `adapters[].model_ref` | 安装用 bundle ref（如 `asr/qwen3_asr:1.0.2`） |
| `adapters[].model_aliases` | `/v1/models` 可能返回的别名（不参与安装） |
| `adapters[].capabilities` | 该模型支持的能力（transcription / speech / chat / …） |
| `adapters[].endpoint` | 端点：标准路由 chat / audio_transcription / audio_translation / audio_speech；自定义路径 ocr / ocr_batch / video_erase / audio_separations（模型经 `?model=` 查询选择，正文不含 `model`） |
| `adapters[].request` | 请求构造规则 |
| `adapters[].response` | 响应解析规则 |
| `adapters[].limits` | 上下文、并发、超时、分块限制 |
| `adapters[].errors` | FlashCLI 错误码 → YaomuStudio 安全错误码映射 |

## 4. 请求构造规则 `request`

```json
{
  "system_prompt": "…",
  "user_template": "…",
  "parameters": { "temperature": 0.2, "max_tokens": 2048 },
  "audio": { "format": "wav", "sample_rate": 16000, "language": "auto" }
}
```

- `system_prompt` / `user_template`：模板字符串，占位符由槽位输入填充。
- `system_prompt_file`：按语言加载的外部提示词文件（如翻译 `subtitle_translation_prompts/{{language}}.md`）。
- `parameters`：透传给 OpenAI 请求的默认参数，可被运行参数覆盖。
- `audio`：音频转写类请求的格式与采样率约束。
- `images`：多模态图片输入占位符（如 OCR 的 `{{image.path}}`）。
- `video` / `mask`：视频与 mask 媒体源占位符（如擦除的 `{{video.source}}`、`{{mask.source}}`）。
- `extra`：协议扩展字段（如 OCR 的 `ocr.format=json`）。
- `speech`：TTS / 克隆配音类请求（`audio_speech`）：
  - `input`：要合成的文本
  - `reference_audio`：参考音频绝对路径（≤ 10 MiB；克隆类 TTS 必填）
  - `reference_text`：参考音频转写文本（校准字幕原文）
  - `language`：语言提示（如 `zh`/`en`/`auto`）
  - `response_format`：返回音频格式（mp3/opus/aac/flac/wav/pcm）
  - `speed`：语速（0.25–4.0）
  - `instructions`：风格指令；无风格能力时忽略

## 5. 响应解析规则 `response`

```json
{
  "type": "text",
  "path": "choices.0.message.content",
  "trim": true
}
```

- `type`：text / json / audio。
- `path`：从响应中取值的路径，支持 `a.b` 与数组下标 `a.0`。
- `audio_encoding`：`type=audio` 时的返回方式，`base64` / `binary` / `path`。FlashCLI `/v1/audio/speech` 直接返回原始音频字节（带 `Content-Type`，由 `response_format` 决定 mp3/opus/aac/flac/wav/pcm），用 `binary`。
- `fields`：json 类型响应按字段提取，如 ASR 的 `{"language":"language","text":"text","segments":"segments"}`。
- ASR `segments[]` 采用 OpenAI `verbose_json` 语义：`{"start","end","text"}`（秒）；语言为 ISO-639-1。
- `trim`：是否去除首尾空白。

## 6. 资源限制 `limits`

```json
{
  "context_window": 8192,
  "max_concurrent": 1,
  "timeout_ms": 120000,
  "chunk": { "max_chars": 4000, "overlap_chars": 200 }
}
```

## 7. 错误映射 `errors`

```json
{ "NOT_FOUND": "MODEL_NOT_FOUND", "RATE_LIMITED": "RESOURCE_EXHAUSTED" }
```

FlashCLI 错误码映射到 YaomuStudio 安全错误码。

## 8. 非目标

- 不定义 FlashCLI 侧实现与 CLI 参数。
- 不定义模型权重清单与 WSL 镜像内容。
