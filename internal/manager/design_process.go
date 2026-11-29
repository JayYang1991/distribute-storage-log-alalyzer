package manager

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

// This trace contains the actual configuration-assistant calls, never runtime
// credentials or provider connection settings. It is scoped to one HTTP request.
type designProcessStep struct {
	ID            int       `json:"id"`
	Round         int       `json:"round"`
	AssistantID   string    `json:"assistant_id"`
	AssistantName string    `json:"assistant_name"`
	Status        string    `json:"status"`
	StartedAt     time.Time `json:"started_at"`
	DurationMS    int64     `json:"duration_ms"`
	SystemPrompt  string    `json:"system_prompt"`
	UserPrompt    string    `json:"user_prompt"`
	Response      string    `json:"response"`
	Error         string    `json:"error,omitempty"`
}

type designProcess struct {
	writer http.ResponseWriter
	stream bool
	steps  []designProcessStep
}

func newDesignProcess(w http.ResponseWriter, r *http.Request) *designProcess {
	p := &designProcess{writer: w, stream: r.URL.Query().Get("stream") == "1"}
	if p.stream {
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Accel-Buffering", "no")
	}
	return p
}

func (p *designProcess) emit(kind string, value interface{}) {
	if !p.stream {
		return
	}
	_ = json.NewEncoder(p.writer).Encode(map[string]interface{}{"type": kind, "data": value})
	if f, ok := p.writer.(http.Flusher); ok {
		f.Flush()
	}
}

func (p *designProcess) completion(assistants []model.DiagnosisAgent, complete diagnosis.AgentDesignCompletion) diagnosis.AgentDesignCompletion {
	return func(ctx context.Context, system, prompt string) (string, error) {
		index := len(p.steps)
		round := index/len(assistants) + 1
		assistant := assistants[index%len(assistants)]
		if meta, ok := diagnosis.DesignStepMetaFromContext(ctx); ok && meta.AssistantID != "" {
			if meta.Round > 0 {
				round = meta.Round
			}
			assistant = model.DiagnosisAgent{ID: meta.AssistantID, Name: meta.AssistantName}
			if meta.IsRepair {
				assistant.Name += "（格式自愈）"
			}
		}
		step := designProcessStep{ID: index + 1, Round: round, AssistantID: assistant.ID, AssistantName: assistant.Name, Status: "running", StartedAt: time.Now().UTC(), SystemPrompt: system, UserPrompt: prompt}
		p.steps = append(p.steps, step)
		p.emit("step", step) // Flush before waiting for the model, including its full input.
		raw, err := complete(ctx, system, prompt)
		step.DurationMS = time.Since(step.StartedAt).Milliseconds()
		step.Response, step.Status = raw, "completed"
		if err != nil {
			step.Status, step.Error = "failed", err.Error()
		}
		p.steps[index] = step
		p.emit("step", step)
		return raw, err
	}
}

func (p *designProcess) finish(result interface{}, err error) {
	if err != nil {
		if p.stream {
			p.emit("error", err.Error())
		} else {
			diagnosisError(p.writer, err)
		}
		return
	}
	if p.stream {
		p.emit("result", result)
		return
	}
	// Additive JSON field keeps existing API consumers compatible.
	encoded, _ := json.Marshal(result)
	var payload map[string]interface{}
	_ = json.Unmarshal(encoded, &payload)
	payload["process"] = p.steps
	diagnosisJSON(p.writer, http.StatusOK, payload)
}
