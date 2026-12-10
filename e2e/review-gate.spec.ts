import { expect, test, type Page } from "@playwright/test";
import {
  holdApproveReview,
  readApproveCalls,
  readApproveInputs,
  readExportCalls,
  releaseApproveReview,
  releaseSaveSubtitle,
  seedHeldSaveSubtitle,
  seedMockControl,
  seedOnboardedSettings,
  seedReviewFixtures,
  seedReviewReadFailure,
  seedReviewScenario,
  seedSaveSubtitleFailure,
  type ReviewGateFixture,
} from "./support";

// 浏览器 mock 只证明 UI 控制面：未保存/保存中/非法时不把本地草稿误当已审批，
// 旧/未知 current_bindings 不提供放行动作，多 pending 逐条批准且不显示总体已审。
// 真实 Core 的摘要绑定、批准事务与导出授权由 Go 用例和真实 Electron 夹具另行覆盖。
test.beforeEach(async ({ page }) => {
  await seedOnboardedSettings(page);
  await seedMockControl(page);
});

const approveButtons = (page: Page) =>
  page.getByRole("button", { name: "Approve", exact: true });

const confirmLabel =
  "I confirm the translation, voice selection and subtitle style";

const confirmCheckbox = (page: Page) =>
  page.getByRole("checkbox", { name: confirmLabel });

const DEMO_RUN = "run-demo-1";
const DEMO_REVISION = "rev-demo-en-1";

/** 人工校正页导出面板默认选中字幕；mix 已放行让 dirty/invalid 成为唯一阻断原因。 */
const approvedMixDeliveryFixture: ReviewGateFixture = {
  id: "fixture-delivery-mix",
  runId: DEMO_RUN,
  type: "delivery",
  language: "en",
  revisionDigest: "mix:run-demo-1:en",
  status: "approved",
  currentBindings: [
    {
      language: "en",
      sourceKind: "delivery_mix",
      sourceId: "task-mix:run-demo-1:en",
    },
  ],
};

const approvedSubtitleDeliveryFixture: ReviewGateFixture = {
  id: "fixture-delivery-subtitle",
  runId: DEMO_RUN,
  type: "delivery",
  language: "en",
  revisionDigest: "delivery:rev-demo-en-1",
  status: "approved",
  currentBindings: [
    {
      language: "en",
      sourceKind: "delivery_revision",
      sourceId: "rev-demo-en-1",
    },
  ],
};

const approvedDeliveryFixtures = [
  approvedMixDeliveryFixture,
  approvedSubtitleDeliveryFixture,
];

const gateCard = (page: Page, reviewId: string) =>
  page.locator(`[data-testid="review-gate"][data-review-id="${reviewId}"]`);

const deliveryAggregate = (page: Page) =>
  page.getByTestId("delivery-review-aggregate");

async function openDelivery(page: Page): Promise<void> {
  await page.goto("/#/pipeline?project=proj-demo");
  await expect(page.getByRole("heading", { level: 1, name: "Full Pipeline" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Delivery review" })).toBeVisible();
}

async function openCorrection(page: Page): Promise<void> {
  await page.goto("/#/projects/proj-demo/correction");
  await expect(page.getByTestId("segment-row").first()).toBeVisible();
}

async function openCorrectionExport(page: Page) {
  await page.getByTestId("mcs-export-open").click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByRole("heading", { name: "Export" })).toBeVisible();
  return dialog.getByTestId("mcs-export-panel");
}

async function closeCorrectionExport(page: Page): Promise<void> {
  await page.getByRole("dialog").getByRole("button", { name: "Close" }).click();
}

const saveCorrectionsButton = (page: Page) =>
  page.getByRole("button", { name: /^Save( corrections)?$/ });

async function editFirstTranslation(page: Page, text: string): Promise<void> {
  await page
    .getByTestId("segment-row")
    .first()
    .getByTestId("segment-translation")
    .fill(text);
  await expect(page.getByText("Unsaved changes", { exact: true })).toHaveCount(1);
}

async function selectExportLanguage(page: Page, language: string): Promise<void> {
  const field = page.locator(".ym-field").filter({ hasText: "Export language" });
  await field.locator(".ym-select__trigger").click();
  await page.locator(`.ym-select__option[data-value="${language}"]`).click();
}

/**
 * 字幕编辑已迁到人工校正页；流水线只保留审核/交付/导出门禁。
 * 未保存、保存中、非法草稿与修订冲突的阻断语义由人工校正页复用同一文案验证。
 */
test("blocks correction export while corrections are unsaved", async ({ page }) => {
  await openCorrection(page);
  await editFirstTranslation(page, "Unsaved draft line");
  let panel = await openCorrectionExport(page);
  await expect(panel.getByTestId("mcs-export-blocked")).toHaveText(
    "Save subtitle corrections before review or export",
  );
  await expect(panel.getByTestId("mcs-export-start")).toBeDisabled();
  // 未选中的导出类型也保持禁用；阻断不制造可越过的入口。
  await expect(
    panel.getByRole("checkbox", { name: "Composed video", exact: true }),
  ).toBeDisabled();
  expect(await readExportCalls(page)).toBe(0);
  expect(await readApproveCalls(page)).toBe(0);

  // 保存成功后解除阻断；导出仍由当前交付审核状态决定。
  await closeCorrectionExport(page);
  await saveCorrectionsButton(page).click();
  await expect(page.locator(".mcs-status")).toHaveText(/Saved/);
  panel = await openCorrectionExport(page);
  // 保存产生新 revision，必须重新生成当前交付门槛；不能把“已保存”当作“已放行”。
  await expect(panel.getByTestId("mcs-export-blocked")).toHaveText(
    "Some current delivery reviews are still pending.",
  );
  await expect(panel.getByTestId("mcs-export-start")).toBeDisabled();
});

test("blocks correction export while a timestamp draft is invalid", async ({ page }) => {
  await seedReviewFixtures(page, approvedDeliveryFixtures);
  await openCorrection(page);

  const first = page.getByTestId("segment-row").first();
  await first.locator("input").first().fill("not-a-timestamp");
  await expect(first.getByText("Invalid timestamp format")).toBeVisible();
  await expect(saveCorrectionsButton(page)).toBeDisabled();

  const panel = await openCorrectionExport(page);
  await expect(panel.getByTestId("mcs-export-blocked")).toHaveText(
    "Fix timestamp issues before review or export",
  );
  await expect(panel.getByTestId("mcs-export-start")).toBeDisabled();
  expect(await readExportCalls(page)).toBe(0);
  expect(await readApproveCalls(page)).toBe(0);
});

test("allows revoking the selected export kind while blocked", async ({ page }) => {
  // 浏览器 mock 只证明 UI 撤销路径：阻断时已选类型仍可取消，且撤销不发导出请求；
  // Core 的交付确认与摘要绑定由 Go 用例和真实 Electron 夹具另行覆盖。
  await seedReviewFixtures(page, approvedDeliveryFixtures);
  await openCorrection(page);

  const first = page.getByTestId("segment-row").first();
  await first.locator("input").first().fill("not-a-timestamp");
  await expect(first.getByText("Invalid timestamp format")).toBeVisible();

  const panel = await openCorrectionExport(page);
  const subtitle = panel.getByRole("checkbox", { name: "Subtitles", exact: true });
  await expect(panel.getByTestId("mcs-export-blocked")).toHaveText(
    "Fix timestamp issues before review or export",
  );
  await expect(subtitle).toBeChecked();
  await expect(subtitle).toBeEnabled();

  await panel.locator("label.ym-checkbox").filter({ hasText: "Subtitles" }).click();
  await expect(subtitle).not.toBeChecked();
  await expect(panel.getByTestId("mcs-export-blocked")).toHaveText(
    "Select at least one export kind.",
  );
  expect(await readExportCalls(page)).toBe(0);
  expect(await readApproveCalls(page)).toBe(0);
});

test("blocks correction export while a save is in flight and restores after it completes", async ({
  page,
}) => {
  await seedHeldSaveSubtitle(page);
  await openCorrection(page);

  await editFirstTranslation(page, "Held save draft");
  await saveCorrectionsButton(page).click();
  await expect(page.getByText("Saving…", { exact: true })).toBeVisible();

  // 保存挂起期间不能导出旧持久 revision，也不能确认重新合成。
  const panel = await openCorrectionExport(page);
  await expect(panel.getByTestId("mcs-export-blocked")).toHaveText(
    "Wait for the current operation to finish",
  );
  await expect(panel.getByTestId("mcs-export-start")).toBeDisabled();
  await expect(
    page.getByRole("button", { name: "Remix", exact: true }),
  ).toBeDisabled();
  expect(await readExportCalls(page)).toBe(0);
  expect(await readApproveCalls(page)).toBe(0);

  await releaseSaveSubtitle(page);
  await expect(page.locator(".mcs-status.mcs-top__save")).toContainText(/Saved/);
  // 保存结束后不再报“写入中”，但新 revision 仍需重新放行当前交付门槛。
  await expect(panel.getByTestId("mcs-export-blocked")).toHaveText(
    "Some current delivery reviews are still pending.",
  );
  await expect(panel.getByTestId("mcs-export-start")).toBeDisabled();
});

test("keeps the draft and export block when saving hits a revision conflict", async ({
  page,
}) => {
  await seedReviewFixtures(page, approvedDeliveryFixtures);
  await seedSaveSubtitleFailure(page, "conflict");
  await openCorrection(page);

  await editFirstTranslation(page, "Conflict draft");
  await saveCorrectionsButton(page).click();
  await expect(
    page.getByRole("alert").filter({
      hasText: "The content changed; reload before saving.",
    }),
  ).toBeVisible();

  // 冲突不覆盖草稿；dirty 继续阻断导出。
  await expect(
    page.getByTestId("segment-row").first().getByTestId("segment-translation"),
  ).toHaveValue("Conflict draft");
  await expect(page.locator(".mcs-status")).toHaveText(/Content changed/);
  await expect(saveCorrectionsButton(page)).toBeEnabled();

  const panel = await openCorrectionExport(page);
  await expect(panel.getByTestId("mcs-export-blocked")).toHaveText(
    "Save subtitle corrections before review or export",
  );
  await expect(panel.getByTestId("mcs-export-start")).toBeDisabled();
  expect(await readExportCalls(page)).toBe(0);
  expect(await readApproveCalls(page)).toBe(0);
});

test("selects the current gate by binding instead of list order", async ({ page }) => {
  // 旧记录故意排在前面：旧 revision、旧 `摘要:语言` 后缀、空 language 多语种门槛
  // 都只有显式 currentBindings 才可操作，列表顺序和 gate.language 不作为当前依据。
  const fixtures: ReviewGateFixture[] = [
    {
      id: "a-translation-en-old",
      runId: DEMO_RUN,
      type: "translation",
      language: "en",
      revisionDigest: "old-revision-digest",
      status: "pending",
      currentBindings: [],
    },
    {
      id: "b-suffixed-en",
      runId: DEMO_RUN,
      type: "translation",
      language: "en",
      revisionDigest: `${DEMO_REVISION}:en`,
      status: "pending",
      currentBindings: [],
    },
    {
      id: "z-translation-en-current",
      runId: DEMO_RUN,
      type: "translation",
      language: "en",
      revisionDigest: DEMO_REVISION,
      status: "pending",
      currentBindings: [
        { language: "en", sourceKind: "translation_revision", sourceId: DEMO_REVISION },
      ],
    },
    {
      id: "delivery-mix-en",
      runId: DEMO_RUN,
      type: "delivery",
      revisionDigest: "mix-en",
      status: "pending",
      currentBindings: [
        { language: "en", sourceKind: "delivery_mix", sourceId: "task-mix-en" },
      ],
    },
    {
      id: "delivery-mix-ja",
      runId: DEMO_RUN,
      type: "delivery",
      revisionDigest: "mix-ja",
      status: "pending",
      currentBindings: [
        { language: "ja", sourceKind: "delivery_mix", sourceId: "task-mix-ja" },
      ],
    },
  ];
  await seedReviewFixtures(page, fixtures);
  await seedReviewScenario(page, { languages: ["en", "ja"] });
  await openDelivery(page);

  // 只有 z-translation-en-current 有当前绑定；旧记录不渲染可操作卡片。
  const currentTranslation = gateCard(page, "z-translation-en-current");
  await expect(currentTranslation).toBeVisible();
  await expect(gateCard(page, "a-translation-en-old")).toHaveCount(0);
  await expect(gateCard(page, "b-suffixed-en")).toHaveCount(0);
  await expect(page.getByTestId("review-history")).toBeVisible();

  await currentTranslation.getByRole("button", { name: "Approve" }).click();
  await expect
    .poll(async () => (await readApproveInputs(page))[0]?.currentBinding)
    .toEqual({
      language: "en",
      sourceKind: "translation_revision",
      sourceId: DEMO_REVISION,
    });

  // 空 language 的两个 delivery 门槛按绑定语种选择：默认 en 只出现 en 当前卡片。
  await expect(gateCard(page, "delivery-mix-en")).toBeVisible();
  await expect(gateCard(page, "delivery-mix-ja")).toHaveCount(0);
  await selectExportLanguage(page, "ja");
  await expect(gateCard(page, "delivery-mix-ja")).toBeVisible();
  await expect(gateCard(page, "delivery-mix-en")).toHaveCount(0);

  await gateCard(page, "delivery-mix-ja").getByRole("button", { name: "Approve" }).click();
  await expect
    .poll(async () => (await readApproveInputs(page)).at(-1)?.currentBinding)
    .toEqual({ language: "ja", sourceKind: "delivery_mix", sourceId: "task-mix-ja" });
});

test("keeps every current pending delivery review individually actionable", async ({ page }) => {
  const fixtures: ReviewGateFixture[] = [
    {
      id: "delivery-mix-en",
      runId: DEMO_RUN,
      type: "delivery",
      revisionDigest: "mix-en",
      status: "pending",
      currentBindings: [
        { language: "en", sourceKind: "delivery_mix", sourceId: "task-mix-en" },
      ],
    },
    {
      id: "delivery-sub-en",
      runId: DEMO_RUN,
      type: "delivery",
      revisionDigest: "delivery:rev-demo-en-1",
      status: "pending",
      currentBindings: [
        {
          language: "en",
          sourceKind: "delivery_revision",
          sourceId: "rev-demo-en-1",
        },
      ],
    },
  ];
  await seedReviewFixtures(page, fixtures);
  await openDelivery(page);

  await expect(gateCard(page, "delivery-mix-en")).toBeVisible();
  await expect(gateCard(page, "delivery-sub-en")).toBeVisible();
  await expect(deliveryAggregate(page)).toHaveText(
    "Some current delivery reviews are still pending.",
  );

  await gateCard(page, "delivery-mix-en").getByRole("button", { name: "Approve" }).click();
  await expect
    .poll(async () => (await readApproveInputs(page))[0]?.currentBinding)
    .toEqual({ language: "en", sourceKind: "delivery_mix", sourceId: "task-mix-en" });
  // 放行一条不代表总体已审：另一条当前 pending 仍必须逐条操作，但不阻塞已选导出。
  await expect(deliveryAggregate(page)).toHaveText(
    "Other current delivery reviews are still pending; they do not block the selected export.",
  );

  await gateCard(page, "delivery-sub-en").getByRole("button", { name: "Approve" }).click();
  await expect
    .poll(async () => (await readApproveInputs(page)).at(-1)?.currentBinding)
    .toEqual({
      language: "en",
      sourceKind: "delivery_revision",
      sourceId: "rev-demo-en-1",
    });
  await expect(deliveryAggregate(page)).toHaveText("All current delivery reviews are approved.");
  await expect(confirmCheckbox(page)).toBeEnabled();
  await expect(page.getByRole("button", { name: "Start export" })).toBeEnabled();
});

test("video export only waits for the final mix review", async ({
  page,
}) => {
  const fixtures: ReviewGateFixture[] = [
    {
      id: "delivery-mix-en",
      runId: DEMO_RUN,
      type: "delivery",
      revisionDigest: "mix-en",
      status: "pending",
      currentBindings: [
        { language: "en", sourceKind: "delivery_mix", sourceId: "task-mix-en" },
      ],
    },
    {
      id: "delivery-sub-en",
      runId: DEMO_RUN,
      type: "delivery",
      revisionDigest: "delivery:rev-demo-en-1",
      status: "pending",
      currentBindings: [
        { language: "en", sourceKind: "delivery_revision", sourceId: "rev-demo-en-1" },
      ],
    },
  ];
  await seedReviewFixtures(page, fixtures);
  await openDelivery(page);

  // 确认框只放行主门槛（mix）；字幕 revision 门槛仍 pending，但不阻塞视频导出。
  await page.getByText(confirmLabel, { exact: true }).click();
  await expect.poll(() => readApproveCalls(page)).toBe(1);
  await expect(deliveryAggregate(page)).toHaveText(
    "Other current delivery reviews are still pending; they do not block the selected export.",
  );
  await expect(confirmCheckbox(page)).toBeChecked();
  await expect(confirmCheckbox(page)).toBeEnabled();
  await expect(page.getByRole("button", { name: "Start export" })).toBeEnabled();

  // 逐条批准剩余门槛后，总体聚合恢复为已审。
  await gateCard(page, "delivery-sub-en").getByRole("button", { name: "Approve" }).click();
  await expect(deliveryAggregate(page)).toHaveText("All current delivery reviews are approved.");
  await expect(confirmCheckbox(page)).toBeChecked();
  await expect(page.getByRole("button", { name: "Start export" })).toBeEnabled();
});

test("keeps a non-primary delivery row approval in the current context", async ({ page }) => {
  // 同语种多条不同 source 的当前交付字幕门槛：被点击行不是导出主轨时，
  // 旧 responses guard 不能按主轨 revision 误判为过期；其他 current track
  // 可逐条批准，但不阻塞本次已审导出（与 Core currentDeliveryDigests 口径一致）。
  const fixtures: ReviewGateFixture[] = [
    {
      id: "delivery-sub-primary",
      runId: DEMO_RUN,
      type: "delivery",
      revisionDigest: "delivery:rev-demo-en-1",
      status: "pending",
      currentBindings: [
        { language: "en", sourceKind: "delivery_revision", sourceId: "rev-demo-en-1" },
      ],
    },
    {
      id: "delivery-sub-secondary",
      runId: DEMO_RUN,
      type: "delivery",
      revisionDigest: "delivery:rev-demo-en-second",
      status: "pending",
      currentBindings: [
        { language: "en", sourceKind: "delivery_revision", sourceId: "rev-demo-en-second" },
      ],
    },
    {
      id: "delivery-sub-other",
      runId: DEMO_RUN,
      type: "delivery",
      revisionDigest: "delivery:rev-demo-en-other",
      status: "pending",
      currentBindings: [
        { language: "en", sourceKind: "delivery_revision", sourceId: "rev-demo-en-other" },
      ],
    },
  ];
  await seedReviewFixtures(page, fixtures);
  await openDelivery(page);
  await page.getByRole("radio", { name: "Subtitles", exact: true }).click();

  const secondary = gateCard(page, "delivery-sub-secondary");
  await secondary.getByRole("button", { name: "Approve" }).click();
  await expect(
    page.getByRole("status").filter({ hasText: "Review approved" }),
  ).toBeVisible();
  await expect.poll(() => readApproveInputs(page)).toEqual([
    {
      reviewId: "delivery-sub-secondary",
      revisionDigest: "delivery:rev-demo-en-second",
      type: "delivery",
      currentBinding: {
        language: "en",
        sourceKind: "delivery_revision",
        sourceId: "rev-demo-en-second",
      },
    },
  ]);
  // 列表及时刷新：非主行变 approved，主行仍 pending，且没有重复批准。
  await expect(secondary.getByText("Approved", { exact: true })).toBeVisible();
  await expect(secondary.getByRole("button", { name: "Approve" })).toHaveCount(0);
  await expect(
    gateCard(page, "delivery-sub-primary").getByText("Pending", { exact: true }),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Start export" })).toBeDisabled();
  expect(await readApproveCalls(page)).toBe(1);

  // 放行实际选中的字幕 revision 后：本次导出已审，其他 current track 仍待放行但不阻塞。
  await gateCard(page, "delivery-sub-primary").getByRole("button", { name: "Approve" }).click();
  const aggregate = deliveryAggregate(page);
  await expect(aggregate).toHaveAttribute("data-relevant-aggregate", "approved");
  await expect(aggregate).toHaveText(
    "Other current delivery reviews are still pending; they do not block the selected export.",
  );
  await expect(confirmCheckbox(page)).toBeChecked();
  await expect(page.getByRole("button", { name: "Start export" })).toBeEnabled();
  await expect(gateCard(page, "delivery-sub-other").getByRole("button", { name: "Approve" })).toBeVisible();
});

test("does not treat a run without a current delivery review as locally confirmed", async ({
  page,
}) => {
  await seedReviewFixtures(page, []);
  await openDelivery(page);

  await expect(page.getByTestId("delivery-review-hint")).toHaveText(
    "The delivery review has not been created yet; wait for it to complete before confirming or exporting.",
  );
  await expect(confirmCheckbox(page)).toBeDisabled();
  await expect(page.locator(".export__blocked")).toHaveText(
    "The delivery review has not been created yet; wait for it to complete before confirming or exporting.",
  );
  await expect(page.getByRole("button", { name: "Start export" })).toBeDisabled();
  expect(await readApproveCalls(page)).toBe(0);
});

test("does not treat a failed review read as no review gate", async ({ page }) => {
  await seedReviewReadFailure(page);
  await openDelivery(page);

  await expect(page.getByTestId("delivery-review-hint")).toHaveText(
    "Review status is unavailable because the review list could not be read. Retry before confirming or exporting.",
  );
  await expect(confirmCheckbox(page)).toBeDisabled();
  await expect(page.getByRole("button", { name: "Start export" })).toBeDisabled();
  expect(await readApproveCalls(page)).toBe(0);
});

test("does not carry a delivery confirmation across export languages", async ({ page }) => {
  await seedReviewScenario(page, { languages: ["en", "ja"] });
  await openDelivery(page);

  await page.getByText(confirmLabel, { exact: true }).click();
  // 默认 demo 同时有 mix 与字幕 revision 当前门槛；逐条放行后才恢复总体确认。
  await page
    .locator('[data-testid="review-gate"][data-source-kind="delivery_revision"]')
    .getByRole("button", { name: "Approve" })
    .click();
  await expect(confirmCheckbox(page)).toBeChecked();
  const exportButton = page.getByRole("button", { name: "Start export" });
  await expect(exportButton).toBeEnabled();

  // 切到 ja 后旧确认不适用：默认 mix 门槛只投影到 en，ja 需要重新显式确认。
  await selectExportLanguage(page, "ja");
  await expect(confirmCheckbox(page)).not.toBeChecked();
  await expect(exportButton).toBeDisabled();
});

test("fails closed when the Core does not report current bindings", async ({ page }) => {
  // 旧服务缺省 current_bindings：不能拿列表第一条或旧 approved 猜当前门槛。
  const fixtures: ReviewGateFixture[] = [
    {
      id: "legacy-translation",
      runId: DEMO_RUN,
      type: "translation",
      language: "en",
      revisionDigest: "legacy",
      status: "pending",
    },
    {
      id: "legacy-delivery",
      runId: DEMO_RUN,
      type: "delivery",
      revisionDigest: "legacy-delivery",
      status: "pending",
    },
  ];
  await seedReviewFixtures(page, fixtures);
  await openDelivery(page);

  await expect(approveButtons(page)).toHaveCount(0);
  await expect(page.getByTestId("review-projection-unknown")).toBeVisible();
  await expect(confirmCheckbox(page)).toBeDisabled();
  await expect(page.getByRole("button", { name: "Start export" })).toBeDisabled();
  expect(await readApproveCalls(page)).toBe(0);
});

test("does not guess when the selected export has no matching current binding", async ({
  page,
}) => {
  // 当前选择的字幕 revision 与 Core 投影不一致：提示而不是拿别的 gate 放行。
  const fixtures: ReviewGateFixture[] = [
    {
      id: "delivery-sub-other",
      runId: DEMO_RUN,
      type: "delivery",
      revisionDigest: "delivery:other-revision",
      status: "pending",
      currentBindings: [
        {
          language: "en",
          sourceKind: "delivery_revision",
          sourceId: "rev-demo-en-other",
        },
      ],
    },
  ];
  await seedReviewFixtures(page, fixtures);
  await openDelivery(page);
  await page.getByRole("radio", { name: "Subtitles", exact: true }).click();

  await expect(page.getByTestId("delivery-unmatched-hint")).toBeVisible();
  const confirm = confirmCheckbox(page);
  await expect(confirm).toBeDisabled();
  await expect(page.getByRole("button", { name: "Start export" })).toBeDisabled();
  expect(await readApproveCalls(page)).toBe(0);
});

test("allows approval records on a paused run", async ({ page }) => {
  await seedReviewScenario(page, { runStatus: "PAUSED" });
  await openDelivery(page);

  const translation = gateCard(page, "rev-trans-en");
  await expect(translation.getByRole("button", { name: "Approve" })).toBeEnabled();
  await translation.getByRole("button", { name: "Approve" }).click();
  await expect(
    page.getByRole("status").filter({ hasText: "Review approved" }),
  ).toBeVisible();
  expect(await readApproveCalls(page)).toBe(1);
});

test("denies new approvals on a terminal run but keeps reviewed export available", async ({
  page,
}) => {
  const fixtures: ReviewGateFixture[] = [
    {
      id: "terminal-translation",
      runId: DEMO_RUN,
      type: "translation",
      language: "en",
      revisionDigest: DEMO_REVISION,
      status: "pending",
      currentBindings: [
        { language: "en", sourceKind: "translation_revision", sourceId: DEMO_REVISION },
      ],
    },
    {
      id: "terminal-delivery-approved",
      runId: DEMO_RUN,
      type: "delivery",
      revisionDigest: "mix-en",
      status: "approved",
      confirmedAt: "2026-11-08T00:00:00.000Z",
      currentBindings: [
        { language: "en", sourceKind: "delivery_mix", sourceId: "task-mix-en" },
      ],
    },
  ];
  await seedReviewFixtures(page, fixtures);
  await seedReviewScenario(page, { runStatus: "SUCCEEDED" });
  await openDelivery(page);

  await expect(
    gateCard(page, "terminal-translation").getByRole("button", { name: "Approve" }),
  ).toBeDisabled();
  await expect(
    page
      .locator(".review-gate__hint")
      .filter({ hasText: "This workflow has finished" }),
  ).toBeVisible();
  expect(await readApproveCalls(page)).toBe(0);

  // 已审核的终态导出例外保留：确认可恢复且导出仍可用。
  const exportButton = page.getByRole("button", { name: "Start export" });
  await expect(exportButton).toBeEnabled();
  await exportButton.click();
  await expect(page.getByRole("status").filter({ hasText: "Export queued" })).toBeVisible();
});

test("does not apply an old approval response after the export language changes", async ({
  page,
}) => {
  const fixtures: ReviewGateFixture[] = [
    {
      id: "delivery-mix-en",
      runId: DEMO_RUN,
      type: "delivery",
      revisionDigest: "mix-en",
      status: "pending",
      currentBindings: [
        { language: "en", sourceKind: "delivery_mix", sourceId: "task-mix-en" },
      ],
    },
    {
      id: "delivery-mix-ja",
      runId: DEMO_RUN,
      type: "delivery",
      revisionDigest: "mix-ja",
      status: "pending",
      currentBindings: [
        { language: "ja", sourceKind: "delivery_mix", sourceId: "task-mix-ja" },
      ],
    },
  ];
  await seedReviewFixtures(page, fixtures);
  await seedReviewScenario(page, { languages: ["en", "ja"] });
  await openDelivery(page);
  await expect(approveButtons(page)).toHaveCount(1);

  await holdApproveReview(page);
  await gateCard(page, "delivery-mix-en")
    .getByRole("button", { name: "Approve" })
    .click();
  await expect.poll(() => readApproveCalls(page)).toBe(1);

  // 批准回包未到前切换导出语种：旧上下文不得回写成功提示或交付确认。
  await selectExportLanguage(page, "ja");
  await expect(gateCard(page, "delivery-mix-ja")).toBeVisible();

  await releaseApproveReview(page);
  await expect(
    page.getByRole("status").filter({ hasText: "Review approved" }),
  ).toHaveCount(0);
  await expect(confirmCheckbox(page)).not.toBeChecked();
  expect(await readApproveCalls(page)).toBe(1);
});

test("shows a refresh-required notice when the post-approval re-read fails", async ({ page }) => {
  await seedReviewScenario(page, { refreshFailure: true });
  await openDelivery(page);

  await approveButtons(page).first().click();
  await expect(
    page.getByRole("status").filter({
      hasText:
        "Review recorded, but the review list could not be refreshed. Reload before exporting.",
    }),
  ).toBeVisible();
  // 重读失败不能假装当前内容已审。
  await expect(confirmCheckbox(page)).not.toBeChecked();
  expect(await readApproveCalls(page)).toBe(1);
});
