package diagnosisclient

import (
	"bufio"
	"encoding/json"
	"fmt"
	"strings"
)

// AGY's streaming protocol carries the authoritative response in a result event.
// Intermediate step text is process output, never a completed model response.
func parseAGYOutput(output string) (string, error) {
	scanner := bufio.NewScanner(strings.NewReader(output))
	scanner.Buffer(make([]byte, 4096), 2<<20)
	for scanner.Scan() {
		var event struct {
			Event  string `json:"event"`
			Result struct {
				Status   string `json:"status"`
				Response string `json:"response"`
				Error    string `json:"error"`
			} `json:"result"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil || event.Event != "result" {
			continue
		}
		if event.Result.Status != "SUCCESS" {
			return "", fmt.Errorf("AGY failed: %s", event.Result.Error)
		}
		if strings.TrimSpace(event.Result.Response) == "" {
			return "", fmt.Errorf("AGY returned no model response; check model availability and denied tool actions")
		}
		return event.Result.Response, nil
	}
	if e := scanner.Err(); e != nil {
		return "", e
	}
	return "", fmt.Errorf("AGY stream ended without a completed result event")
}
