import { expect, test } from "@playwright/test";
import { estimateProjectEta, roundEtaMinutes } from "../ui/src/domain/projectEta";
import type { PipelineNodeKey, WorkflowRun } from "../ui/src/domain/types";

function runWith(
  nodes: { key: PipelineNodeKey; status: "pending" | "running" | "done" | "skipped" | "waiting_review"; progress?: number }[],
  overrides: Partial<WorkflowRun> = {},
): WorkflowRun {
  return {
    id: "run-1",
    projectId: "proj-1",
    name: "test",
    template: "tool_erase",
    modeType: "subtitle_erase_dialog_only",
    status: "RUNNING",
    sourceLanguage: "zh",
    languages: ["en"],
    inputAssetIds: [],
    nodes: nodes.map((node) => ({
      key: node.key,
      status: node.status,
      progress: node.progress ?? 0,
    })),
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
    ...overrides,
  };
}

const NOW = Date.parse("2026-01-01T00:00:00Z");

test("estimates remaining minutes for every project node type", () => {
  const keys: PipelineNodeKey[] = [
    "03_separate",
    "04_extract",
    "05_erase",
    "06_translate",
    "07_clone",
    "08_mix",
  ];
  for (const key of keys) {
    const eta = estimateProjectEta({
      now: NOW,
      run: runWith([{ key, status: "running", progress: 0 }], {
        template: key === "05_erase" ? "tool_erase" : "custom_pipeline",
      }),
      durationMs: 120_000,
    });
    expect(eta.kind, key).toBe("minutes");
    if (eta.kind === "minutes") expect(eta.minutes, key).toBeGreaterThan(0);
  }

  const full = estimateProjectEta({
    now: NOW,
    run: runWith(
      [
        { key: "04_extract", status: "running", progress: 0 },
        { key: "05_erase", status: "pending" },
        { key: "06_translate", status: "pending" },
        { key: "07_clone", status: "pending" },
        { key: "08_mix", status: "pending" },
      ],
      { template: "full_pipeline", modeType: "full_pipeline" },
    ),
    durationMs: 120_000,
  });
  expect(full.kind).toBe("minutes");
  if (full.kind === "minutes") expect(full.minutes).toBeGreaterThan(10);
});

test("uses media duration, languages and progress without fabricating precision", () => {
  const shortRun = runWith([{ key: "05_erase", status: "running", progress: 0 }]);
  const longRun = runWith([{ key: "05_erase", status: "running", progress: 0 }]);
  const shortEta = estimateProjectEta({ now: NOW, run: shortRun, durationMs: 60_000 });
  const longEta = estimateProjectEta({ now: NOW, run: longRun, durationMs: 200_000 });
  expect(shortEta.kind).toBe("minutes");
  expect(longEta.kind).toBe("minutes");
  if (shortEta.kind === "minutes" && longEta.kind === "minutes") {
    expect(longEta.minutes).toBeGreaterThan(shortEta.minutes);
  }

  const oneLang = estimateProjectEta({
    now: NOW,
    run: runWith([{ key: "06_translate", status: "running" }], { languages: ["en"] }),
    durationMs: 120_000,
  });
  const twoLang = estimateProjectEta({
    now: NOW,
    run: runWith([{ key: "06_translate", status: "running" }], { languages: ["en", "ja"] }),
    durationMs: 120_000,
  });
  expect(oneLang.kind).toBe("minutes");
  expect(twoLang.kind).toBe("minutes");
  if (oneLang.kind === "minutes" && twoLang.kind === "minutes") {
    expect(twoLang.minutes).toBeGreaterThan(oneLang.minutes);
  }

  const half = estimateProjectEta({
    now: NOW,
    run: runWith([{ key: "05_erase", status: "running", progress: 50 }]),
    durationMs: 120_000,
  });
  const full = estimateProjectEta({
    now: NOW,
    run: runWith([{ key: "05_erase", status: "running", progress: 0 }]),
    durationMs: 120_000,
  });
  expect(half.kind).toBe("minutes");
  expect(full.kind).toBe("minutes");
  if (half.kind === "minutes" && full.kind === "minutes") {
    expect(half.minutes).toBeLessThan(full.minutes);
  }
});

test("distinguishes waiting states and nearing completion", () => {
  const waitingReview = estimateProjectEta({
    now: NOW,
    run: runWith([{ key: "06_translate", status: "waiting_review", progress: 100 }], {
      status: "WAITING_REVIEW",
    }),
    durationMs: 120_000,
  });
  expect(waitingReview).toEqual({ kind: "waiting_review" });

  const waitingResource = estimateProjectEta({
    now: NOW,
    run: runWith([{ key: "05_erase", status: "running" }]),
    durationMs: 120_000,
    waitingResource: true,
  });
  expect(waitingResource).toEqual({ kind: "waiting_resource" });

  const nearlyDone = estimateProjectEta({
    now: Date.parse("2026-01-01T00:20:00Z"),
    run: runWith([{ key: "05_erase", status: "running", progress: 0 }]),
    durationMs: 60_000,
  });
  expect(nearlyDone).toEqual({ kind: "soon" });

  expect(estimateProjectEta({ now: NOW, durationMs: 120_000 })).toEqual({ kind: "soon" });
  expect(roundEtaMinutes(2.1)).toBe(3);
  expect(roundEtaMinutes(18)).toBe(20);
  expect(roundEtaMinutes(47)).toBe(45);
  expect(roundEtaMinutes(74)).toBe(70);
});
