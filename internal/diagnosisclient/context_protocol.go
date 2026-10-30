package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

// Probe without credentials so a legacy redirect or authentication response
// cannot expose a runtime token. Missing capability discovery means legacy v1.
func (c *Client) contextProtocol(ctx context.Context) int {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.ManagerURL, "/")+"/api/diagnosis/client/capabilities", nil)
	if err != nil {
		return 0
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if c.HTTP != nil {
		client.Transport = c.HTTP.Transport
	}
	response, err := client.Do(request)
	if err != nil {
		return 0
	}
	defer response.Body.Close()
	var result struct {
		Version int `json:"context_protocol_version"`
	}
	if response.StatusCode != 200 || json.NewDecoder(io.LimitReader(response.Body, 1024)).Decode(&result) != nil || result.Version < 1 {
		return 0
	}
	if result.Version > diagnosis.ContextProtocolVersion {
		return diagnosis.ContextProtocolVersion
	}
	return result.Version
}
