import { expect, test } from "@playwright/test";
import {
  exportBaseName,
  exportNamingExtension,
  exportNamingPreview,
  validateExportNamingTemplate,
} from "../ui/src/domain/exportNaming";

test("validates export naming templates with the same token rules as Core", () => {
  expect(validateExportNamingTemplate("{project}_{language}")).toBe(true);
  expect(validateExportNamingTemplate("episode-{project}")).toBe(true);
  expect(validateExportNamingTemplate("")).toBe(false);
  expect(validateExportNamingTemplate("   ")).toBe(false);
  expect(validateExportNamingTemplate("{project}_{lang}")).toBe(false);
  expect(validateExportNamingTemplate("{project")).toBe(false);
  expect(validateExportNamingTemplate("line\nbreak")).toBe(false);
  expect(validateExportNamingTemplate("字".repeat(201))).toBe(false);
});

test("previews export filenames with Core sanitization and bounds", () => {
  expect(exportBaseName("项目:A/B", "en", "{project}_{language}")).toBe("项目_A_B_en");
  expect(exportBaseName("CON", "en", "{project}")).toBe("_CON");
  expect(exportBaseName("name", "en", " {project}_{language}. ")).toBe("name_en");
  expect(exportBaseName("   ", "en", "{project}")).toBe("export");

  const long = exportBaseName("字".repeat(300), "en", "{project}_{language}");
  expect(new TextEncoder().encode(long).length).toBeLessThanOrEqual(240);
  expect([...long].length).toBeLessThanOrEqual(120);
  expect(long).not.toContain("\uFFFD");

  expect(exportNamingExtension("ass")).toBe(".ass");
  expect(exportNamingPreview("demo", "en", "{project}_{language}", ".mp4")).toBe("demo_en.mp4");
  expect(exportNamingPreview("demo", "en", "{project}.SRT", ".srt")).toBe("demo.srt");
});
