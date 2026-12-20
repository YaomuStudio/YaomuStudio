"""字幕擦除分片：小间隙合并与镜头/上限边界行为。"""

from __future__ import annotations

import importlib.util
import sys
import types
import unittest
from pathlib import Path

RUNNER_SRC = Path(__file__).resolve().parents[1] / "src"
REMOVER = (
    RUNNER_SRC
    / "yaomustudio_runner"
    / "resources"
    / "subtitle_remover"
    / "video_subtitle_remover.py"
)


def load_remover():
    stubs: dict[str, types.ModuleType] = {}

    def stub(name: str) -> types.ModuleType:
        module = types.ModuleType(name)
        stubs[name] = module
        return module

    numpy = stub("numpy")
    numpy.ndarray = object
    scipy = stub("scipy")
    scipy_ndimage = stub("scipy.ndimage")
    scipy.ndimage = scipy_ndimage
    pil = stub("PIL")
    pil_image = stub("PIL.Image")

    class _Image:
        Image = object

    pil_image.Image = _Image
    pil.Image = pil_image
    pil.ImageFilter = object
    scene_detect = stub("scene_detect")
    scene_detect.detect_scenes = lambda *args, **kwargs: []
    serve_client = stub("serve_client")

    class ServeClient:
        pass

    class ServeConfig:
        pass

    class ServeError(RuntimeError):
        pass

    serve_client.ServeClient = ServeClient
    serve_client.ServeConfig = ServeConfig
    serve_client.ServeError = ServeError

    module_name = "video_subtitle_remover_under_test"
    saved = {name: sys.modules.get(name) for name in (*stubs, module_name)}
    try:
        for name, module in stubs.items():
            sys.modules[name] = module
        spec = importlib.util.spec_from_file_location(module_name, REMOVER)
        assert spec and spec.loader
        module = importlib.util.module_from_spec(spec)
        sys.modules[module_name] = module
        spec.loader.exec_module(module)
        return module
    finally:
        for name, original in saved.items():
            if original is None:
                sys.modules.pop(name, None)
            else:
                sys.modules[name] = original


def frames(count: int) -> list[Path]:
    return [Path(f"{index}.png") for index in range(1, count + 1)]


def item(start: int, end: int) -> dict:
    return {
        "start_frame": start,
        "end_frame": end,
        "bbox": [0, 0, 100, 50],
        "text": "不进入进度日志的字幕",
    }


class EraseBatchingTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        cls.module = load_remover()

    def units(self, positions, count, **kwargs):
        work_units, covered, subtitle_count = self.module._iter_subtitle_work_units(
            positions,
            frames(count),
            75,
            **kwargs,
        )
        return work_units, covered, subtitle_count

    def test_small_gap_merges_two_subtitle_segments(self) -> None:
        positions = [item(10, 20), item(30, 40)]

        unmerged, _, _ = self.units(positions, 50, gap_merge_frames=0)
        self.assertEqual(len(unmerged), 2)

        merged, covered, subtitle_count = self.units(
            positions, 50, gap_merge_frames=12, max_core_frames=75
        )
        self.assertEqual(len(merged), 1)
        self.assertEqual(subtitle_count, 2)
        self.assertEqual(covered, set(range(10, 21)) | set(range(30, 41)))
        paths = merged[0][1]
        self.assertEqual([int(path.stem) for path in paths], list(range(10, 41)))
        # 间隙帧进入推理窗口但不属于覆盖帧（无 mask、回填保留原帧）。
        self.assertNotIn(25, covered)

    def test_large_gap_stays_split(self) -> None:
        merged, _, _ = self.units(
            [item(10, 20), item(40, 50)],
            60,
            gap_merge_frames=12,
            max_core_frames=75,
        )
        self.assertEqual(len(merged), 2)

    def test_span_limit_blocks_merge(self) -> None:
        merged, _, _ = self.units(
            [item(10, 20), item(30, 40)],
            50,
            gap_merge_frames=12,
            max_core_frames=25,
        )
        self.assertEqual(len(merged), 2)

    def test_scene_boundary_blocks_merge(self) -> None:
        scenes = [{"start_frame": 1, "end_frame": 25}, {"start_frame": 26, "end_frame": 50}]
        merged, _, _ = self.units(
            [item(10, 20), item(30, 40)],
            50,
            scenes=scenes,
            gap_merge_frames=12,
            max_core_frames=75,
        )
        self.assertEqual(len(merged), 2)

    def test_long_covered_block_respects_effective_segment_frames(self) -> None:
        work_units, _, _ = self.module._iter_subtitle_work_units(
            [item(1, 100)],
            frames(100),
            30,
            gap_merge_frames=12,
            max_core_frames=30,
        )
        self.assertEqual([len(unit[1]) for unit in work_units], [30, 30, 30, 10])

    def test_default_policy_merges_scattered_items_in_same_scene(self) -> None:
        positions = [
            {
                "start_frame": 1,
                "end_frame": 10,
                "bbox": [0, 0, 100, 50],
                "text": "watermark",
            },
            {
                "start_frame": 1,
                "end_frame": 10,
                "bbox": [900, 900, 1000, 950],
                "text": "subtitle",
            },
        ]
        work_units, covered, subtitle_count = self.module._iter_subtitle_work_units(
            positions,
            frames(10),
            114,
            gap_merge_frames=12,
            max_core_frames=114,
        )
        self.assertEqual(len(work_units), 1)
        self.assertEqual(subtitle_count, 2)
        self.assertEqual(covered, set(range(1, 11)))
        self.assertEqual(
            [int(path.stem) for path in work_units[0][1]],
            list(range(1, 11)),
        )

    def test_canonical_shape_buckets(self) -> None:
        portrait = self.module._canonical_inference_canvas(1080, 1920, 103680)
        self.assertEqual(portrait, (240, 432))
        self.assertLessEqual(portrait[0] * portrait[1], 103680)
        landscape = self.module._canonical_inference_canvas(1920, 1080, 103680)
        self.assertIsNotNone(landscape)
        self.assertGreater(landscape[0], landscape[1])
        self.assertLessEqual(landscape[0] * landscape[1], 103680)
        self.assertIsNone(self.module._canonical_inference_canvas(1080, 1920, 0))
        self.assertEqual(self.module._canonical_frame_bucket(69, 121), 121)
        self.assertEqual(self.module._canonical_frame_bucket(9, 121), 121)
        self.assertEqual(self.module._canonical_frame_bucket(57, 81), 81)
        self.assertEqual(self.module._canonical_frame_bucket(9, 81), 81)
        self.assertEqual(self.module._canonical_frame_bucket(57, None), 121)
        self.assertEqual(self.module._canonical_frame_bucket(130, 121), 130)


class EraseWindowCacheTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        cls.module = load_remover()

    def test_window_cache_key_is_stable_and_param_sensitive(self) -> None:
        source = "a" * 64
        params = {"segment_frames": 114, "seed": 42}
        first = self.module.build_window_cache_key(source, params)
        second = self.module.build_window_cache_key(source, dict(reversed(list(params.items()))))
        self.assertEqual(first, second)
        self.assertEqual(len(first), 64)
        self.assertNotEqual(first, self.module.build_window_cache_key(source, {"segment_frames": 113, "seed": 42}))
        self.assertNotEqual(first, self.module.build_window_cache_key("b" * 64, params))
        for bad in ("", "A" * 64, "g" * 64, "a" * 63):
            with self.subTest(bad=bad):
                with self.assertRaises(ValueError):
                    self.module.build_window_cache_key(bad, params)

    def test_store_restore_round_trip_and_corruption_rejection(self) -> None:
        import tempfile

        key = "c" * 64
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "cache"
            output = Path(tmp) / "out"
            root.mkdir()
            output.mkdir()
            payloads = {"1.png": b"one", "2.png": b"two"}
            for name, data in payloads.items():
                (output / name).write_bytes(data)

            self.assertTrue(
                self.module._store_cached_unit(root, key, 1, list(payloads), output)
            )
            for name in payloads:
                (output / name).unlink()

            self.assertTrue(
                self.module._restore_cached_unit(root, key, 1, list(payloads), output)
            )
            for name, data in payloads.items():
                self.assertEqual((output / name).read_bytes(), data)

            # 错误 key / 帧清单不匹配必须拒绝并重算。
            self.assertFalse(
                self.module._restore_cached_unit(root, "d" * 64, 1, list(payloads), output)
            )
            self.assertFalse(
                self.module._restore_cached_unit(root, key, 1, ["1.png"], output)
            )

            # 内容被篡改（同尺寸但哈希不同）必须拒绝，不能复用坏帧。
            unit_dir = root / "unit-0002"
            self.assertTrue(
                self.module._store_cached_unit(root, key, 2, list(payloads), output)
            )
            self.assertTrue(unit_dir.is_dir())
            (unit_dir / "1.png").write_bytes(b"bad")
            self.assertFalse(
                self.module._restore_cached_unit(root, key, 2, list(payloads), output)
            )
            self.assertFalse(unit_dir.exists())


if __name__ == "__main__":
    unittest.main()
