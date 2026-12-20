package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
)

func TestValidateExportNamingTemplate(t *testing.T) {
	valid := []string{"{project}_{language}", "{language}-{project}", "episode-{project}"}
	for _, template := range valid {
		if err := validateExportNamingTemplate(template); err != nil {
			t.Fatalf("template %q rejected: %v", template, err)
		}
	}
	invalid := []string{
		"",
		"   ",
		"{project}_{lang}",
		"{project",
		"project}",
		"id-{unknown}",
		"line\nbreak",
		strings.Repeat("字", exportNamingTemplateMaxRunes+1),
	}
	for _, template := range invalid {
		if err := validateExportNamingTemplate(template); err == nil {
			t.Fatalf("template %q accepted, want invalid request", template)
		}
	}
}

func TestExportBaseNameSanitizesAndBounds(t *testing.T) {
	svc := &Service{}
	cases := []struct {
		name     string
		project  string
		language string
		template string
		want     string
	}{
		{"basic", "项目:A/B", "en", "{project}_{language}", "项目_A_B_en"},
		{"trim punctuation", "name", "en", " {project}_{language}. ", "name_en"},
		{"reserved device", "CON", "en", "{project}", "_CON"},
		{"reserved with extension in base", "NUL.txt", "en", "{project}", "_NUL.txt"},
		{"fallback", "   ", "en", "{project}", "export"},
	}
	for _, tc := range cases {
		if got := svc.exportBaseName(tc.project, tc.language, tc.template); got != tc.want {
			t.Fatalf("%s: exportBaseName = %q, want %q", tc.name, got, tc.want)
		}
	}
	long := svc.exportBaseName(strings.Repeat("字", 300), "en", "{project}_{language}")
	if !utf8.ValidString(long) {
		t.Fatalf("long name is not valid UTF-8: %q", long)
	}
	if len([]byte(long)) > exportBaseMaxBytes {
		t.Fatalf("long name bytes = %d, want <= %d", len([]byte(long)), exportBaseMaxBytes)
	}
	if utf8.RuneCountInString(long) > exportBaseMaxRunes {
		t.Fatalf("long name runes = %d, want <= %d", utf8.RuneCountInString(long), exportBaseMaxRunes)
	}
}

func TestLinkExportFileTrackedUsesParenthesizedSuffixes(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(t.TempDir(), "source.mp3")
	if err := os.WriteFile(source, []byte("mp3-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	firstTemp := filepath.Join(t.TempDir(), "first.tmp")
	secondTemp := filepath.Join(t.TempDir(), "second.tmp")
	for _, path := range []string{firstTemp, secondTemp} {
		if err := os.WriteFile(path, []byte("mp3-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	first, err := linkExportFile(firstTemp, dir, "same.MP3", ".mp3")
	if err != nil {
		t.Fatal(err)
	}
	second, err := linkExportFile(secondTemp, dir, "same", ".mp3")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(first) != "same.mp3" || filepath.Base(second) != "same (2).mp3" {
		t.Fatalf("collision names = %q, %q", filepath.Base(first), filepath.Base(second))
	}
}

func TestValidateExportRequestChecksNamingTemplate(t *testing.T) {
	req := ExportRequest{
		ProjectID:      "project-1",
		Kind:           domain.ExportKindAudio,
		Format:         domain.ExportFormatWAV,
		OutputDirGrant: t.TempDir(),
		NamingTemplate: "{project}_{lang}",
	}
	if err := validateExportRequest(req); err == nil {
		t.Fatal("invalid naming template accepted")
	}
	req.NamingTemplate = "{project}_{language}"
	if err := validateExportRequest(req); err != nil {
		t.Fatalf("valid export request rejected: %v", err)
	}
}
