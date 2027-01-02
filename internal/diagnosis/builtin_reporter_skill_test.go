package diagnosis

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestBuiltinWordReportSkill_ValidAndCompiles(t *testing.T) {
	sk := BuiltinWordReportSkill()
	if sk.ID != BuiltinWordReportSkillID {
		t.Fatalf("unexpected skill ID: %q", sk.ID)
	}
	if strings.TrimSpace(sk.Content) == "" {
		t.Fatal("SKILL.md content must not be empty")
	}
	script, ok := sk.Files["scripts/render_report.py"]
	if !ok || strings.TrimSpace(script) == "" {
		t.Fatal("expected scripts/render_report.py in skill files")
	}
	if len(script) > model.MaxDiagnosisSkillFileLen {
		t.Fatalf("render_report.py exceeds MaxDiagnosisSkillFileLen (%d > %d)", len(script), model.MaxDiagnosisSkillFileLen)
	}
	if !strings.Contains(script, "python-docx") || !strings.Contains(script, "Microsoft YaHei") || !strings.Contains(script, "PAGE") {
		t.Fatal("render_report.py missing expected python-docx / CJK font / page number logic")
	}

	check := CheckSkillSecurityAndSyntax(sk, nil)
	if !check.Passed {
		t.Fatalf("CheckSkillSecurityAndSyntax failed: %+v", check.Findings)
	}

	pyBin, err := exec.LookPath("python3")
	if err != nil {
		t.Log("python3 not installed; skipping py_compile check")
		return
	}
	tmpDir := t.TempDir()
	scriptPath := filepath.Join(tmpDir, "render_report.py")
	if err := os.WriteFile(scriptPath, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(pyBin, "-m", "py_compile", scriptPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("python3 -m py_compile failed: %v\n%s", err, string(out))
	}
}
