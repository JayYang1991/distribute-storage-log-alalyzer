package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/agentcli"
)

func runAutopilotCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("autopilot requires an action: list, get, trigger, or runs")
	}
	action := args[0]
	fs := flag.NewFlagSet("agent-cli autopilot "+action, flag.ContinueOnError)
	fs.SetOutput(out)
	configPath := fs.String("config", agentcli.DefaultConfigPath(), "local configuration file")
	managerURL := fs.String("manager-url", "", "Manager HTTP/HTTPS URL")
	apiToken := fs.String("api-token", "", "API bearer token (or DIAGNOSIS_API_TOKEN env)")
	id := fs.String("id", "", "autopilot ID")
	payload := fs.String("payload", "", "optional trigger payload text")
	limit := fs.Int("limit", 20, "maximum run records to return")
	asJSON := fs.Bool("json", false, "output in JSON format")
	if err := fs.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}

	base, token, err := resolveSkillManagerAndToken(*configPath, *managerURL, *apiToken)
	if err != nil {
		return err
	}

	httpClient := &http.Client{Timeout: 30 * time.Second}
	doReq := func(method, path string, body io.Reader) ([]byte, int, error) {
		req, err := http.NewRequestWithContext(ctx, method, base+path, body)
		if err != nil {
			return nil, 0, err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		return data, resp.StatusCode, err
	}

	switch action {
	case "list":
		data, status, err := doReq(http.MethodGet, "/api/diagnosis/autopilots", nil)
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return fmt.Errorf("HTTP %d: %s", status, strings.TrimSpace(string(data)))
		}
		if *asJSON {
			_, err = fmt.Fprintln(out, string(bytes.TrimSpace(data)))
			return err
		}
		var list []struct {
			ID           string `json:"id"`
			Name         string `json:"name"`
			Enabled      bool   `json:"enabled"`
			TargetKind   string `json:"target_kind"`
			ScheduleCron string `json:"schedule_cron"`
			LastStatus   string `json:"last_status"`
			RunCount     int    `json:"run_count"`
		}
		if err := json.Unmarshal(data, &list); err != nil {
			return err
		}
		if len(list) == 0 {
			_, err = fmt.Fprintln(out, "No autopilots found.")
			return err
		}
		for _, ap := range list {
			state := "paused"
			if ap.Enabled {
				state = "enabled"
			}
			cron := ap.ScheduleCron
			if cron == "" {
				cron = "webhook-only"
			}
			fmt.Fprintf(out, "%s\t%s\t%s\t%s\tcron=%s\truns=%d\tlast=%s\n", ap.ID, ap.Name, state, ap.TargetKind, cron, ap.RunCount, ap.LastStatus)
		}
		return nil

	case "get":
		if strings.TrimSpace(*id) == "" {
			return errors.New("--id is required")
		}
		data, status, err := doReq(http.MethodGet, "/api/diagnosis/autopilots/"+url.PathEscape(strings.TrimSpace(*id)), nil)
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return fmt.Errorf("HTTP %d: %s", status, strings.TrimSpace(string(data)))
		}
		if *asJSON {
			_, err = fmt.Fprintln(out, string(bytes.TrimSpace(data)))
			return err
		}
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, data, "", "  "); err != nil {
			_, err = fmt.Fprintln(out, string(bytes.TrimSpace(data)))
			return err
		}
		_, err = fmt.Fprintln(out, pretty.String())
		return err

	case "trigger":
		if strings.TrimSpace(*id) == "" {
			return errors.New("--id is required")
		}
		bodyBytes, _ := json.Marshal(map[string]string{"payload": *payload})
		data, status, err := doReq(http.MethodPost, "/api/diagnosis/autopilots/"+url.PathEscape(strings.TrimSpace(*id))+"/trigger", bytes.NewReader(bodyBytes))
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return fmt.Errorf("HTTP %d: %s", status, strings.TrimSpace(string(data)))
		}
		if *asJSON {
			_, err = fmt.Fprintln(out, string(bytes.TrimSpace(data)))
			return err
		}
		var resp struct {
			OK  bool `json:"ok"`
			Run struct {
				ID     string `json:"id"`
				JobID  string `json:"job_id"`
				Status string `json:"status"`
			} `json:"run"`
		}
		if err := json.Unmarshal(data, &resp); err != nil {
			_, err = fmt.Fprintln(out, string(bytes.TrimSpace(data)))
			return err
		}
		_, err = fmt.Fprintf(out, "Triggered run=%s job=%s status=%s\n", resp.Run.ID, resp.Run.JobID, resp.Run.Status)
		return err

	case "runs":
		if strings.TrimSpace(*id) == "" {
			return errors.New("--id is required")
		}
		path := "/api/diagnosis/autopilots/" + url.PathEscape(strings.TrimSpace(*id)) + "/runs?limit=" + strconv.Itoa(*limit)
		data, status, err := doReq(http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return fmt.Errorf("HTTP %d: %s", status, strings.TrimSpace(string(data)))
		}
		if *asJSON {
			_, err = fmt.Fprintln(out, string(bytes.TrimSpace(data)))
			return err
		}
		var runs []struct {
			ID            string `json:"id"`
			TriggerSource string `json:"trigger_source"`
			Status        string `json:"status"`
			JobID         string `json:"job_id"`
			StartedAt     string `json:"started_at"`
		}
		if err := json.Unmarshal(data, &runs); err != nil {
			return err
		}
		if len(runs) == 0 {
			_, err = fmt.Fprintln(out, "No autopilot runs recorded.")
			return err
		}
		for _, r := range runs {
			fmt.Fprintf(out, "%s\t%s\t%s\tjob=%s\t%s\n", r.ID, r.TriggerSource, r.Status, r.JobID, r.StartedAt)
		}
		return nil

	default:
		return fmt.Errorf("unknown autopilot action %q (expected list, get, trigger, or runs)", action)
	}
}
