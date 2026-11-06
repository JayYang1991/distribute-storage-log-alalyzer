package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"testing"
)

func TestLogDownloadBudget_DefaultsAndGetters(t *testing.T) {
	emptyCfg := model.DiagnosisConfig{}
	if got := emptyCfg.GetMaxPrefetchSingleFileMB(); got != 100 {
		t.Fatalf("expected default single file limit 100 MiB, got %d", got)
	}
	if got := emptyCfg.GetMaxPrefetchTotalMB(); got != 500 {
		t.Fatalf("expected default total limit 500 MiB, got %d", got)
	}

	customCfg := model.DiagnosisConfig{
		MaxPrefetchSingleFileMB: 256,
		MaxPrefetchTotalMB:      1500,
	}
	if got := customCfg.GetMaxPrefetchSingleFileMB(); got != 256 {
		t.Fatalf("expected custom single file limit 256 MiB, got %d", got)
	}
	if got := customCfg.GetMaxPrefetchTotalMB(); got != 1500 {
		t.Fatalf("expected custom total limit 1500 MiB, got %d", got)
	}
}

func TestLogDownloadBudget_Validation(t *testing.T) {
	tests := []struct {
		name    string
		cfg     model.DiagnosisConfig
		wantErr bool
	}{
		{
			name:    "empty config uses valid defaults",
			cfg:     model.DiagnosisConfig{},
			wantErr: false,
		},
		{
			name: "valid standard preset",
			cfg: model.DiagnosisConfig{
				MaxPrefetchSingleFileMB: 100,
				MaxPrefetchTotalMB:      500,
			},
			wantErr: false,
		},
		{
			name: "valid heavy preset",
			cfg: model.DiagnosisConfig{
				MaxPrefetchSingleFileMB: 256,
				MaxPrefetchTotalMB:      1500,
			},
			wantErr: false,
		},
		{
			name: "valid edge limits",
			cfg: model.DiagnosisConfig{
				MaxPrefetchSingleFileMB: 10,
				MaxPrefetchTotalMB:      50,
			},
			wantErr: false,
		},
		{
			name: "single exceeds total",
			cfg: model.DiagnosisConfig{
				MaxPrefetchSingleFileMB: 600,
				MaxPrefetchTotalMB:      500,
			},
			wantErr: true,
		},
		{
			name: "single below minimum 10",
			cfg: model.DiagnosisConfig{
				MaxPrefetchSingleFileMB: 9,
				MaxPrefetchTotalMB:      500,
			},
			wantErr: true,
		},
		{
			name: "single above maximum 2048",
			cfg: model.DiagnosisConfig{
				MaxPrefetchSingleFileMB: 2049,
				MaxPrefetchTotalMB:      5000,
			},
			wantErr: true,
		},
		{
			name: "total below minimum 50",
			cfg: model.DiagnosisConfig{
				MaxPrefetchSingleFileMB: 20,
				MaxPrefetchTotalMB:      49,
			},
			wantErr: true,
		},
		{
			name: "total above maximum 10240",
			cfg: model.DiagnosisConfig{
				MaxPrefetchSingleFileMB: 100,
				MaxPrefetchTotalMB:      10241,
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateConfig(tt.cfg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateConfig() err = %v, wantErr = %v", err, tt.wantErr)
			}
		})
	}
}

func TestLogDownloadBudget_MakeTaskPropagation(t *testing.T) {
	cfg := model.DiagnosisConfig{
		MaxPrefetchSingleFileMB: 200,
		MaxPrefetchTotalMB:      800,
		Agents: []model.DiagnosisAgent{
			{ID: "agent-1", Name: "Agent 1", Instructions: "analyze logs", Executor: "builtin"},
		},
		SREAgentID: "agent-1",
	}

	job, err := NewJob("test-user", "test-archive", "storage latency high", cfg)
	if err != nil {
		t.Fatalf("failed to create job: %v", err)
	}

	run := model.DiagnosisRun{
		ID:      "run-1",
		IssueID: job.Issues[0].ID,
	}

	task := MakeTask(job, run)
	if task.MaxPrefetchSingleFileMB != 200 {
		t.Fatalf("expected Task.MaxPrefetchSingleFileMB = 200, got %d", task.MaxPrefetchSingleFileMB)
	}
	if task.MaxPrefetchTotalMB != 800 {
		t.Fatalf("expected Task.MaxPrefetchTotalMB = 800, got %d", task.MaxPrefetchTotalMB)
	}
}
