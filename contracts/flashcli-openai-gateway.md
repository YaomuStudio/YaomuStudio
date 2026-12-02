# FlashCLI OpenAI 网关契约 v1

状态：设计基线，待模型规则补充。适用于 YaomuStudio 与 FlashCLI 本机模型网关之间的调用约定。

## 1. 定位

- YaomuStudio 是 **FlashCLI OpenAI 模型端 + 业务适配层**。
- FlashCLI 是独立模型网关（服务/守护进程），YaomuStudio 只连接，不负责进程生命周期。
- 模型运行、权重下载/缓存/升级、WSL 镜像（Windows）由 FlashCLI 负责。
- 具体模型适配规则（槽位映射、prompt、参数、结果解析、错误码）在 YaomuStudio 内。

调用链：

```text
YaomuStudio ── HTTP(127.0.0.1) ──> FlashCLI OpenAI 网关 ──> 模型
```

## 2. 传输

- 协议：HTTP，回环地址 `127.0.0.1`。
- 无 TLS、无 token。
- 只允许本机回环；YaomuStudio 不得把网关地址暴露给局域网。
- 固定端口：FlashCLI 侧固定，YaomuStudio 默认经环境变量覆盖：

  ```text
  FLASHCLI_OPENAI_BASE_URL=http://127.0.0.1:<port>
  ```

  `port` 为 TBD，由 FlashCLI 提供；端口占用时 FlashCLI 启动失败，YaomuStudio 显示“模型服务不可用”。

## 3. 端点

| 端点 | 用途 |
|---|---|
| `GET /health` | 网关存活 |
| `GET /version` | FlashCLI 版本（用于兼容矩阵），TBD 若未提供则以 `/v1/models` 能力声明兜底 |
| `GET /v1/models` | 模型列表与能力 |
| `POST /v1/chat/completions` | 文本/翻译类调用，支持 `stream=false` 与 SSE `stream=true` |
| `POST /v1/audio/transcriptions` | ASR；响应支持 `verbose_json`（含词级 `time_stamps`） |
| `POST /v1/audio/speech` | TTS/语音合成；克隆配音允许扩展字段 `reference_text` / `instruct` / `language` / `quality_mode` |
| `POST /v1/audio/separations` | 音频分离：`stems` 支持 `voice`/`ambience`，输入为 `file`/`audio_url`/`audio_path` 三选一，`output_format` 支持 `wav`/`mp3`，`output_directory` 必填 |

待确认：是否支持 `POST /v1/audio/translations`、embeddings。

## 4. 鉴权与安全

- 无 token；依赖回环隔离。
- YaomuStudio 侧校验 Host/Origin，只接受本机回环。
- 网关不得绑定 `0.0.0.0`。
- 请求/响应不得包含密钥；日志不得写 prompt、音频正文、模型输出。

## 5. 权重与安装

- 权重由 FlashCLI 下载/缓存/升级。
- YaomuStudio 在安装引导页或设置页触发下载并展示进度。
- 下载进度协议 TBD（进度查询接口或 SSE 事件）。
- 卸载 YaomuStudio 不卸载 FlashCLI，权重保留。

## 6. 版本兼容

- YaomuStudio ↔ FlashCLI 存在版本兼容矩阵。
- YaomuStudio 通过 `GET /version`（或 `GET /v1/models` 能力声明）判断兼容性。
- 不兼容时显示可读提示，不静默降级。

## 7. 错误码

- 复用 OpenAI 风格错误结构：

  ```json
  { "error": { "message": "...", "type": "...", "code": "..." } }
  ```

- 映射到 YaomuStudio 的安全错误码（TBD 按模型规则补充）。

## 8. 模型适配（YaomuStudio 内）

每个模型/槽位需提供：

- 模型 ID
- 槽位与能力
- 请求构造（prompt、参数、音频格式）
- 响应解析与校验
- 参数映射
- 错误码转换
- 上下文/并发限制

规则由用户后续提供；适配器只写业务规则，不写通用 OpenAI 传输。

## 9. 取消与流式

- chat 支持 SSE，`data: [DONE]` 结束。
- 取消以 HTTP 断开为信号；FlashCLI 应停止生成。
- 超时/重试由 YaomuStudio 适配层控制。

## 10. 非目标

- 不定义 FlashCLI 内部 CLI/安装参数。
- 不定义 WSL 镜像内容与模型权重清单。
- 不把模型业务规则写进 FlashCLI 通用协议层。
