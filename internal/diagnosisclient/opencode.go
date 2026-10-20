package diagnosisclient

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Keep provider/login configuration local, but override tool permissions for
// this invocation. The named primary agent also overrides per-agent defaults.
// These permissions are an OpenCode policy, not an operating-system sandbox.
func openCodeEnvironment(base []string) []string {
	overrides := []string{
		`OPENCODE_CONFIG_CONTENT={"share":"disabled","autoupdate":false,"permission":"deny","agent":{"dist-log-diagnosis":{"description":"Platform diagnostic JSON protocol","mode":"primary","permission":"deny","prompt":"Follow the supplied diagnostic role and task. Return only the platform JSON envelope. Request logs through that envelope; do not use native tools."}}}`,
		`OPENCODE_PERMISSION={"*":"deny"}`,
		`OPENCODE_DISABLE_AUTOUPDATE=true`,
		`OPENCODE_DISABLE_CLAUDE_CODE=true`,
		`OPENCODE_DISABLE_DEFAULT_PLUGINS=true`,
		`OPENCODE_AUTO_SHARE=false`,
	}
	keys := map[string]bool{}
	for _, entry := range overrides {
		key, _, _ := strings.Cut(entry, "=")
		keys[key] = true
	}
	env := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if !keys[strings.ToUpper(key)] {
			env = append(env, entry)
		}
	}
	return append(env, overrides...)
}

// run --format json emits completed text parts, rather than text deltas.
// De-duplicate repeated updates by part ID and reject errors even if the CLI
// exits zero. Never relay provider errors, which may contain credentials.
func parseOpenCodeOutput(output string) (string, error) {
	parts := []string{}
	indexes := map[string]int{}
	finished := false
	for _, line := range strings.Split(output, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event struct {
			Type string `json:"type"`
			Part struct {
				ID     string `json:"id"`
				Text   string `json:"text"`
				Reason string `json:"reason"`
			} `json:"part"`
		}
		if json.Unmarshal([]byte(line), &event) != nil {
			return "", fmt.Errorf("opencode produced invalid JSON events")
		}
		switch event.Type {
		case "step_start":
			finished = false
		case "error":
			return "", fmt.Errorf("opencode reported an error; inspect local provider configuration/login")
		case "text":
			if index, ok := indexes[event.Part.ID]; event.Part.ID != "" && ok {
				parts[index] = event.Part.Text
			} else {
				indexes[event.Part.ID] = len(parts)
				parts = append(parts, event.Part.Text)
			}
		case "step_finish":
			finished = event.Part.Reason == "stop" || event.Part.Reason == "end_turn"
		}
	}
	answer := strings.TrimSpace(strings.Join(parts, "\n"))
	if answer == "" || !finished {
		return "", fmt.Errorf("opencode produced no completed answer")
	}
	return answer, nil
}
