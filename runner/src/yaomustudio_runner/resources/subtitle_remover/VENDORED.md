# subtitle_remover 随包分发（vendored）

来源：团队仓 `video-subtitle-remover-yaomu`
（`http://192.168.2.134:4000/chenping/video-subtitle-remover-yaomu`），
vendored 自 commit `b0554172f00c48314687c093d273798e885b7786`（2026-11-20）。

用途：05 字幕擦除执行客户端。输入是帧目录 + OCR 产出的
`srt_positions.json`；模型推理走受管
`flashcli serve aodianyun/MiniMax-Remover:1.0.5` 的
`POST /v1/video/erase`。本目录不含 GPU/torch。

维护口径：

- 本目录是上游快照；功能修改先提上游仓，再同步快照并更新上面的 commit。
- Runner 适配器以子进程调用 `video_subtitle_remover.py`，接口仅限
  `--frames-dir/--positions-file/--output-dir/--server-url`
  （见 runner 门控测试白名单）。FlashCLI serve 除 host/port 外可附带已准入的
  `--max-pixels`（按显存档位）；不追加
  `--checkpoint/--api-key/--max-graphs/--output-root` 等未准入参数。
- 抽帧与回封装由 Runner 用宿主注入的 `FFMPEG_BIN`/`FFPROBE_BIN` 完成。
- 第三方依赖见同目录 `requirements.txt`；须在执行镜像内预先安装。
