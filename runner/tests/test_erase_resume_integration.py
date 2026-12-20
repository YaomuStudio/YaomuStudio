"""窗口级断点续跑的真实客户端集成验证（需要 numpy/Pillow/scipy）。

在带擦除依赖的 Python 环境中运行，验证：
1. 首次执行提交一次网关推理并写出帧；
2. 相同 key 重试完全跳过推理，且输出帧逐字节一致；
3. 不同 key 不复用缓存。
"""

from __future__ import annotations

import sys
import tempfile
import unittest
from pathlib import Path

try:
    import numpy as np
    from PIL import Image
except Exception:  # pragma: no cover - 轻量测试环境跳过
    np = None
    Image = None

RUNNER_SRC = Path(__file__).resolve().parents[1] / "src"
REMOVER_DIR = RUNNER_SRC / "yaomustudio_runner" / "resources" / "subtitle_remover"
for entry in (str(RUNNER_SRC), str(REMOVER_DIR)):
    if entry not in sys.path:
        sys.path.insert(0, entry)

if np is not None:
    import video_subtitle_remover as remover
else:  # pragma: no cover
    remover = None


class _FakeResult:
    def __init__(self, frames) -> None:
        self.frames = frames
        self.job_id = "fake-job"

    def summary(self) -> str:
        return "fake"


class _FakeConfig:
    base_url = "http://fake-gateway"


class _FakeClient:
    def __init__(self) -> None:
        self.config = _FakeConfig()
        self.max_frames = 121
        self.max_pixels = 103680
        self.calls = 0

    def erase_frames(self, frames, masks, **kwargs):
        import numpy as np

        self.calls += 1
        out = np.array(frames, copy=True)
        # 仅修改 non-zero mask 区域，模拟推理输出可被缓存复用。
        active = masks > 0
        if active.any():
            out[active] = 128
        return _FakeResult(out)

    def summary(self) -> str:
        return "fake-summary"


@unittest.skipUnless(np is not None, "numpy/Pillow/scipy unavailable")
class EraseResumeIntegrationTests(unittest.TestCase):
    def _make_frames(self, root: Path):
        frames_dir = root / "frames"
        frames_dir.mkdir()
        for index in (1, 2, 3):
            arr = np.full((64, 64, 3), 20 * index, dtype=np.uint8)
            Image.fromarray(arr, mode="RGB").save(frames_dir / f"{index}.png")

    def _run(self, frames_dir: Path, output_dir: Path, cache_root: Path, key: str, client):
        positions = [{
            "index": 1,
            "text": "test",
            "start_frame": 1,
            "end_frame": 3,
            "bbox": [0, 0, 32, 32],
        }]
        remover.process_and_save_by_segments(
            client=client,
            image_paths=[frames_dir / f"{i}.png" for i in (1, 2, 3)],
            positions=positions,
            orig_width=64,
            orig_height=64,
            output_dir=output_dir,
            segment_frames=114,
            crop_fixed_expansion_px=0,
            lookback_frames=4,
            mask_dilate_iterations=1,
            pipeline_mask_iterations=1,
            frame_expand_frames=0,
            scenes=[{"start_frame": 1, "end_frame": 3}],
            max_merge_area_ratio=0.0,
            shape_bucket=True,
            checkpoint_root=cache_root,
            checkpoint_key=key,
        )

    def test_cache_hit_skips_inference_and_matches_output_bytes(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_frames(root)
            frames_dir = root / "frames"
            cache_root = root / "cache"
            cache_root.mkdir()
            key = "a" * 64

            client = _FakeClient()
            out1 = root / "out1"
            out1.mkdir()
            self._run(frames_dir, out1, cache_root, key, client)
            self.assertEqual(client.calls, 1)
            first_bytes = {name: (out1 / name).read_bytes() for name in ("1.png", "2.png", "3.png")}

            out2 = root / "out2"
            out2.mkdir()
            self._run(frames_dir, out2, cache_root, key, client)
            self.assertEqual(client.calls, 1, "cache hit must not call inference again")
            for name, data in first_bytes.items():
                self.assertEqual((out2 / name).read_bytes(), data)

            out3 = root / "out3"
            out3.mkdir()
            self._run(frames_dir, out3, cache_root, "b" * 64, client)
            self.assertEqual(client.calls, 2, "different key must recompute")


if __name__ == "__main__":
    unittest.main()
