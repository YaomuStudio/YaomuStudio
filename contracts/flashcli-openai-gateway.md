# FlashCLI OpenAI 网关契约 v1

状态：已按 FlashCLI `v1.0.13.20261202` 权威规范（`flashserver_gateway_scheduler_spec`、`bundle_serve_protocols` 及各能力分类标准）对齐，并覆盖 `flashserver 1.2.3.20261217` 自定义路由超时与 `scheduler.max_loaded` 行为。适用于 YaomuStudio 与 FlashCLI 本机模型网关（flashserver）之间的调用约定。

## 1. 定位

- YaomuStudio 是 **FlashCLI OpenAI 模型端 + 业务适配层**。
- FlashCLI（flashserver）是独立本地模型网关/守护进程，YaomuStudio 只连接，不负责进程生命周期。
- 模型运行、权重下载/缓存/升级、调度、WSL 镜像（Windows）由 flashserver 负责。
- 具体模型适配规则（槽位映射、prompt、参数、结果解析、错误码）在 YaomuStudio 内。
- **单一模型执行与管理入口**：所有模型能力（`asr`、`ocr`、`translate`、`separation`、`voice-clone`、`subtitle-erase`）均以 `flashserver` `/v1/*` 为唯一模型推理通道，以 `/api/v1/*` 为唯一模型缓存/预载/卸载/任务进度管理通道。Core 与本地复合编排工具（如整轨配音时间轴对齐脚本）统一连接同一网关端点，不在客户端或本地 Runner 内另起私有 `flashcli run` / `flashcli serve` 进程，也不在业务层直接调用特定平台的虚拟化命令行或扫描内部缓存目录。

调用链：

```text
YaomuStudio Core / 本地复合脚本 ── HTTP(127.0.0.1) ──> flashserver ──> 模型 serve 子进程（loopback）
```

## 2. 传输与端口

- 协议：HTTP，回环地址 `127.0.0.1`。
- 端口/地址解析：打包态优先通过宿主平台适配层从受控运行时发现信息解析实际回环端点并核验版本准入，不把固定 **8790** 当作唯一硬编码来源；网关不可达或不兼容时，Core 编辑与本地媒体能力保持可用，模型槽位报告不可用。
- 端口/地址经环境变量覆盖：

  ```text
  FLASHCLI_OPENAI_BASE_URL=http://127.0.0.1:8790
  ```

  显式空字符串表示禁用网关连接。
- flashserver 暴露两个命名空间：
  - `/v1/*`：OpenAI 兼容网关（推理，应用只调用这里）。
  - `/api/v1/*`：管理 API（模型列表/预载/卸载/调度/任务/设备；不承载推理）。
- 子模型 serve 进程只绑定 loopback，端点从不暴露给应用。

## 3. 鉴权与安全

- 回环隔离为第一道边界；flashserver 配置了 token 时，`/v1/*` 与 `/api/v1/*` 均需 `Authorization: Bearer <token>`（OpenAI SDK 风格）。
- YaomuStudio 侧校验 Host/Origin，只接受本机回环；不把网关地址暴露给局域网。
- 网关不得绑定 `0.0.0.0`；子进程端点绑定 loopback。
- 请求/响应不得包含密钥；日志不得写 prompt、音频正文、模型输出。
- 模型业务规则（prompt、参数、错误映射）在 YaomuStudio 侧，不进入 flashserver。

## 4. 端点

### 4.1 网关 `/v1/*`（OpenAI 兼容，能力门控）

| 端点 | 用途 |
|---|---|
| `GET /v1/models`、`GET /v1/models/{id}` | 模型列表与能力（主机拥有；Anthropic 形状在带 `anthropic-version` 时返回） |
| `POST /v1/chat/completions` | 文本/翻译/多模态；`stream=false` 或 SSE `stream=true`（`data: [DONE]` 结束） |
| `POST /v1/completions` | 文本补全 |
| `POST /v1/responses`（+ 子路由） | Responses API |
| `POST /v1/embeddings`、`POST /v1/moderations` | 向量/审核 |
| `POST /v1/audio/transcriptions` | ASR；`verbose_json` 含 `segments`（`{"start","end","text"}`，秒）与 `text` |
| `POST /v1/audio/translations` | 音频翻译 |
| `POST /v1/audio/speech` | TTS/语音合成；`response_format` = mp3/opus/aac/flac/wav/pcm，返回原始音频字节 + 媒体类型 |
| `POST /v1/images/*` | 图像生成/编辑/变体 |
| `POST /v1/videos`（+ 子路由） | 视频生成与任务 |
| `POST /v1/messages`、`POST /v1/messages/count_tokens` | Anthropic Messages |
| `WS /v1/realtime` | 实时会话 |

标准路由仅在模型声明对应能力时可用；未声明返回能力错误（不静默转发）。

### 4.2 自定义路径 `/v1/*`（模型经 `register_routes` 注册，网关原样转发）

| 端点 | 用途 | 模型选择 |
|---|---|---|
| `POST /v1/ocr` | OCR 单/多图结构化结果 | `?model=` 查询 |
| `POST /v1/ocr/batch` | OCR 批量多输出 | `?model=` 查询 |
| `GET /v1/ocr/info` | OCR 能力/限制/运行状态 | `?model=` 查询 |
| `POST /v1/video/erase` | 视频擦除（掩码引导修复）；`async` 时返回 202 + job | `?model=` 查询 |
| `GET /v1/video/erase/jobs/{id}`、`…/files/{job}/{path}`、`…/info` | 擦除任务/产物 | `?model=` 查询 |
| `POST /v1/audio/separations` | 音频分离（voice/ambience）；同步，`output_directory` 必填，正文不含 `model` | `?model=` 查询 |

自定义路径不被能力门控；模型由 `?model=<namespace/model|ref>` 选择，网关转发前剥离该查询。

- `flashserver >= 1.2.3` 对不持有能力门控的自定义路由施加 `scheduler.non_gated_timeout_seconds` 上限（默认 30 秒）；超时返回 HTTP 504 `request_timeout`。该超时只覆盖模型就绪后的转发执行时间，但长音频分离与 OCR 首批预热仍可能触顶。
- 客户端遇到 `request_timeout` 必须映射为明确的模型请求超时（可手动重试），不得伪装成能力未验证，也不得自动重放：网关超时后上游 serve worker 可能仍在处理，立即重发会在单模型队列里排入重复长请求。
- OCR 客户端首批先发送 1 帧完成图捕获/预热，再按批次处理；超时后不得删除上游仍可能读取的抽帧目录，需要 positions 的模板不得静默降级为纯 ASR。

### 4.3 管理 `/api/v1/*`（仅安装引导/设置页使用，不承载推理）

- `GET /api/v1/models`、`POST /api/v1/models/preload`、`POST /api/v1/models/unload`
- `GET /api/v1/devices`、`GET /api/v1/scheduler`、`GET /api/v1/jobs/{id}`、`GET /api/v1/ws`
- `GET/PATCH /api/v1/settings`、`GET/POST/DELETE /api/v1/apps/*`、`GET /api/v1/logs`

## 5. 模型选择

- 标准路由：正文 `model`（JSON）或 `multipart` 表单 `model` 字段；`GET /v1/models` 无选择。
- 自定义路径：`?model=` 查询；正文可省略 `model`。
- 取值：FlashHub `namespace/model` 或完整 bundle ref `owner/name:version`。flashserver 内部解析为具体 ref；`device_id` 从不暴露。
- 正文与查询选择器并存时必须一致，否则 `400 model_conflict`。

## 6. 权重与安装

- 权重由 flashserver 下载/缓存/升级；`/api/v1/models/preload` 仅磁盘预载，`resident` 启停由调度器内部管理，应用不 start/stop 模型。
- `scheduler.max_loaded=0` 表示不限制常驻模型数量；在 12GB 级设备上 OCR、ASR、分离、擦除、翻译同时常驻会超卖显存并导致自定义路由推理挂起。Core 启动时以短超时、best-effort 调用 `GET/PATCH /api/v1/settings`：当网关返回 `max_loaded=0` 时请求设为 `1`（其他值不覆盖）；网关不支持或不可达只记录告警，不阻塞 Core 启动。
- YaomuStudio 在安装引导页/设置页经 `/api/v1/*` 触发预载并展示进度（轮询 `GET /api/v1/jobs/{id}`）。
- Windows 与 Linux 共用同一套 `/api/v1/*` HTTP 管理控制面；Core 服务层不按操作系统分支拼装命令行拉取权重或读取网关私有目录。
- 卸载 YaomuStudio 不卸载 FlashCLI，权重保留。

## 7. 错误码与重试

网关复用 OpenAI 风格错误结构：

```json
{ "error": { "message": "...", "type": "...", "code": "..." } }
```

| HTTP | code | 语义 |
|---|---|---|
| 400 | `model_conflict` | 选择器冲突 |
| 404 | `model_not_found` | 模型不存在 |
| 409 | `model_busy` | 卸载/预载冲突（可 `wait_seconds` 或 `force`） |
| 429 | `queue_full` | 队列满，带 `Retry-After` |
| 501 | `capability_not_implemented` | 声明但主机未实现 |
| 502/503 | `model_starting` / `model_preparing` | 模型启动中/预载中，带 `Retry-After` |
| 503 | `no_placement`（`no_compatible_runtime` / `resource_exhausted`） | 无可调度资源 |
| 504 | `request_timeout` | 非门控自定义路由超过网关上限（默认 30 秒）；映射为模型超时可手动重试，不自动重放 |

- `model_preparing`：自动拉取不阻塞首请求，返回 503 + `Retry-After`（5–60s，策略见 flashserver 规范）+ `X-Flashcli-Preload-Job`；客户端重试。
- `model_starting`：`Retry-After: 2`。
- 5xx/429 由 YaomuStudio 适配层按 `Retry-After` 重试；错误码到 YaomuStudio 安全错误码的映射在 `model-adapter-rules` 内。
- 能力错误：标准路由未声明能力时返回网关能力错误。

## 8. 版本兼容

- YaomuStudio ↔ FlashCLI 存在版本兼容矩阵。
- YaomuStudio 通过 `GET /v1/models` 能力声明（或管理 API）判断兼容性。
- 不兼容时显示可读提示，不静默降级。

## 9. 模型适配（YaomuStudio 内）

每个模型/槽位需提供：

- 模型 ID（`/v1/models` 真实 ID，规则唯一主键）与安装 ref
- 槽位与能力
- 请求构造（prompt、参数、音频/图像/视频/mask 媒体源）
- 响应解析与校验（含音频返回编码）
- 参数映射
- 错误码转换
- 上下文/并发限制

规则是数据而非代码；适配器只写业务规则，不写通用 OpenAI 传输。详见 `model-adapter-rules.md`。

## 10. 取消与流式

- chat/responses 支持 SSE，`data: [DONE]` 结束。
- 取消以 HTTP 断开为信号；flashserver 释放租约、取消上游请求。
- 视频擦除等长任务用 `async` + job 轮询；同步超时返回 504 且任务后台继续。
- 视频擦除的排队/运行/产物清理走 `DELETE /v1/video/erase/jobs/{id}`：排队任务可取消，运行中的模型任务不会中断，但必须显式清理以避免孤儿 job 占用单模型队列；调用方在超时、取消、失败与进程终止路径都需尝试清理。
- 网关 `429 queue_full`、`503 server_busy/model_preparing/model_starting`、`409 model_busy` 按 `Retry-After` 做有界重试；到预算后返回明确可重试 busy 错误，不得伪装成超时。

## 10.1 跨平台文件路径边界（Path Mapping）

- Core 业务数据库、资产表与界面只存储宿主原生路径及资产标识，不存储虚拟化挂载路径。
- 当调用方与 `flashserver` 共享同一宿主文件系统命名空间（如 Linux 原生部署）时，网关请求与响应中的本地文件路径采用恒等映射。
- 当调用方运行在 Windows 宿主而 `flashserver` 运行在受管 WSL2 环境时，仅在网关 HTTP 客户端（及回调网关的受控复合脚本）出入口执行宿主盘符路径与 WSL 挂载路径（`/mnt/<drive>/...`）的受控双向转换；参考音频切片等临时输入必须落在可映射的工作区目录内，不得写到网关不可见的临时目录。

## 11. 非目标

- 不定义 FlashCLI 内部 CLI/安装参数。
- 不定义 WSL 镜像内容与模型权重清单。
- 不把模型业务规则写进 FlashCLI 通用协议层。
- 不允许本地媒体 Runner 维护第二套与 `/v1/*` 平行的长期模型执行适配器。
