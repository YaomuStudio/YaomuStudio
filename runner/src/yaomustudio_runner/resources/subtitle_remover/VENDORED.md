# subtitle_remover 随包分发（vendored）

来源：团队仓 `video-subtitle-remover-yaomu`
（`http://192.168.2.134:4000/chenping/video-subtitle-remover-yaomu`），
vendored 自 commit `b0554172f00c48314687c093d273798e885b7786`（2026-11-20）。

用途：05 字幕擦除执行客户端。输入是帧目录 + OCR 产出的
`srt_positions.json`；模型推理走本机 flashserver 网关
`POST /v1/video/erase?model=...`（2026-12-08 起不再由 Runner 自起
`flashcli serve`）。本目录不含 GPU/torch。

维护口径：

- 本目录是上游快照；功能修改先提上游仓，再同步快照并更新上面的 commit。
- 本地增量（2026-12-08，待上游同步）：`serve_client.py` 支持 `model`
  （给自定义路径追加网关 `?model=` 选择器），`video_subtitle_remover.py`
  增加 `--model`；同步上游后删除本条。
- 本地增量（2026-12-18，待上游同步）：`serve_client.py` 对 429/503 与
  `409 model_busy` 按 `Retry-After` 做有界退避（`ServeConfig.busy_timeout`），
  超时/取消/失败时 DELETE 远端作业，并通过 `ServeConfig.progress` 输出不含
  字幕文本的进度事件；`video_subtitle_remover.py` 读取
  `YAOMU_ERASE_PROGRESS_FILE`（Runner 内部环境变量，不新增 CLI 参数）写入
  JSONL 安全进度，并在异常时记录错误码；同镜头相邻覆盖块间隙 ≤12 帧且合并跨度
  不超过有效分段上限时合并为同一推理段（间隙帧无 mask、回填保留原帧），并按
  网关 `/info` 的 `max_frames` 动态收敛单段跨度；进度额外记录 shape 首次/复用
  与已见形状数，供真机评估 CUDA Graph 命中率（不改变推理输入）。
- 本地增量（2026-12-20，待上游同步）：默认按镜头合并全部字幕/水印为同一推理
  单元（`--max-merge-area-ratio` 默认改为 0，不再因 bbox 并集面积比逐条拆分），
  `--segment-frames` 默认 114（配合网关 `max_frames=121`）；新增 `--shape-bucket`
  （默认开启）：把每个推理窗口放到按原视频方向与网关 `max_pixels` 计算的固定
  推理画布并补齐到统一 4n+1 帧桶，使整条视频尽量共享同一 `(frames,height,width)`
  形状以复用网关 CUDA Graph（未命中时捕获代价远高于推理）；`serve_client.py`
  轮询单次读超时从 60s 放宽到 `min(300, request_timeout)`，避免长作业/首次捕获
  被误判 `connection_failed`。
- Runner 适配器以子进程调用 `video_subtitle_remover.py`，接口仅限
  `--frames-dir/--positions-file/--output-dir/--server-url/--model`
  （见 runner 门控测试白名单）。直连 FlashCLI serve 时 `--model` 留空；
  不追加 `--checkpoint/--api-key/--max-graphs/--output-root` 等未准入参数。
- 抽帧与回封装由 Runner 用宿主注入的 `FFMPEG_BIN`/`FFPROBE_BIN` 完成。
- 第三方依赖见同目录 `requirements.txt`；须在执行镜像内预先安装。
