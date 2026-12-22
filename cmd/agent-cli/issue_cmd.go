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

func runIssueCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("issue requires an action: search, get, runs, run-messages, create, comment, cancel, or rerun")
	}
	action := args[0]
	fs := flag.NewFlagSet("agent-cli issue "+action, flag.ContinueOnError)
	fs.SetOutput(out)
	configPath := fs.String("config", agentcli.DefaultConfigPath(), "local configuration file")
	managerURL := fs.String("manager-url", "", "Manager HTTP/HTTPS URL")
	apiToken := fs.String("api-token", "", "API bearer token (or DIAGNOSIS_API_TOKEN env)")
	id := fs.String("id", "", "task/job ID")
	query := fs.String("q", "", "search query")
	status := fs.String("status", "", "status filter")
	kind := fs.String("kind", "", "kind filter (all|squad|solo|diagnosis)")
	squadID := fs.String("squad", "", "squad ID")
	agentID := fs.String("agent", "", "agent ID")
	archiveID := fs.String("archive", "", "archive ID")
	issueID := fs.String("issue", "", "stage/issue ID")
	runID := fs.String("run", "", "run ID")
	title := fs.String("title", "", "task title")
	description := fs.String("description", "", "task description")
	body := fs.String("body", "", "comment body")
	guidance := fs.String("guidance", "", "rerun guidance")
	limit := fs.Int("limit", 50, "max items to return")
	compact := fs.Bool("compact", false, "return compact fields")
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
	doReq := func(method, reqPath string, payload interface{}) ([]byte, int, error) {
		var r io.Reader
		if payload != nil {
			raw, err := json.Marshal(payload)
			if err != nil {
				return nil, 0, err
			}
			r = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(ctx, method, base+reqPath, r)
		if err != nil {
			return nil, 0, err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		return data, resp.StatusCode, err
	}

	printResp := func(data []byte, code int) error {
		if code < 200 || code >= 300 {
			return fmt.Errorf("HTTP %d: %s", code, strings.TrimSpace(string(data)))
		}
		_, err := fmt.Fprintln(out, string(bytes.TrimSpace(data)))
		return err
	}

	switch action {
	case "search":
		params := url.Values{}
		if *query != "" {
			params.Set("q", *query)
		}
		if *status != "" {
			params.Set("status", *status)
		}
		if *kind != "" {
			params.Set("kind", *kind)
		}
		if *squadID != "" {
			params.Set("squad_id", *squadID)
		}
		if *agentID != "" {
			params.Set("agent_id", *agentID)
		}
		if *archiveID != "" {
			params.Set("archive_id", *archiveID)
		}
		if *limit > 0 {
			params.Set("limit", strconv.Itoa(*limit))
		}
		if *compact {
			params.Set("compact", "true")
		}
		data, code, err := doReq(http.MethodGet, "/api/diagnosis/tasks/search?"+params.Encode(), nil)
		if err != nil {
			return err
		}
		if *asJSON {
			return printResp(data, code)
		}
		if code < 200 || code >= 300 {
			return fmt.Errorf("HTTP %d: %s", code, strings.TrimSpace(string(data)))
		}
		var res struct {
			Total int `json:"total"`
			Items []struct {
				ID           string `json:"id"`
				Kind         string `json:"kind"`
				Status       string `json:"status"`
				Title        string `json:"title"`
				WaitingHuman bool   `json:"waiting_human"`
			} `json:"items"`
		}
		if err := json.Unmarshal(data, &res); err != nil {
			return err
		}
		if len(res.Items) == 0 {
			_, err = fmt.Fprintln(out, "No tasks found.")
			return err
		}
		for _, item := range res.Items {
			flagStr := ""
			if item.WaitingHuman {
				flagStr = " [WAITING_HUMAN]"
			}
			_, _ = fmt.Fprintf(out, "%s\t%s\t%s%s\t%s\n", item.ID, item.Kind, item.Status, flagStr, item.Title)
		}
		return nil
	case "get":
		if strings.TrimSpace(*id) == "" {
			return errors.New("issue get requires --id")
		}
		data, code, err := doReq(http.MethodGet, "/api/diagnosis/jobs/"+url.PathEscape(strings.TrimSpace(*id)), nil)
		if err != nil {
			return err
		}
		if code < 200 || code >= 300 {
			return fmt.Errorf("HTTP %d: %s", code, strings.TrimSpace(string(data)))
		}
		if *compact {
			var obj map[string]interface{}
			if json.Unmarshal(data, &obj) == nil {
				delete(obj, "events")
				delete(obj, "messages")
				delete(obj, "config")
				compactRaw, _ := json.Marshal(obj)
				data = compactRaw
			}
		}
		_, err = fmt.Fprintln(out, string(bytes.TrimSpace(data)))
		return err
	case "runs":
		if strings.TrimSpace(*id) == "" {
			return errors.New("issue runs requires --id")
		}
		data, code, err := doReq(http.MethodGet, "/api/diagnosis/tasks/"+url.PathEscape(strings.TrimSpace(*id))+"/runs", nil)
		if err != nil {
			return err
		}
		return printResp(data, code)
	case "run-messages":
		if strings.TrimSpace(*id) == "" {
			return errors.New("issue run-messages requires --id")
		}
		params := url.Values{}
		if *issueID != "" {
			params.Set("issue_id", *issueID)
		}
		if *runID != "" {
			params.Set("run_id", *runID)
		}
		if *limit > 0 {
			params.Set("limit", strconv.Itoa(*limit))
		}
		data, code, err := doReq(http.MethodGet, "/api/diagnosis/tasks/"+url.PathEscape(strings.TrimSpace(*id))+"/run-messages?"+params.Encode(), nil)
		if err != nil {
			return err
		}
		return printResp(data, code)
	case "create":
		if strings.TrimSpace(*title) == "" {
			return errors.New("issue create requires --title")
		}
		reqBody := map[string]interface{}{
			"title":       strings.TrimSpace(*title),
			"description": strings.TrimSpace(*description),
		}
		if strings.TrimSpace(*squadID) != "" {
			reqBody["squad_id"] = strings.TrimSpace(*squadID)
		}
		if strings.TrimSpace(*agentID) != "" {
			reqBody["direct_agent_id"] = strings.TrimSpace(*agentID)
		}
		if strings.TrimSpace(*archiveID) != "" {
			reqBody["archive_id"] = strings.TrimSpace(*archiveID)
		}
		data, code, err := doReq(http.MethodPost, "/api/diagnosis/squad-tasks", reqBody)
		if err != nil {
			return err
		}
		return printResp(data, code)
	case "comment":
		if strings.TrimSpace(*id) == "" || strings.TrimSpace(*body) == "" {
			return errors.New("issue comment requires --id and --body")
		}
		reqBody := map[string]interface{}{
			"content": strings.TrimSpace(*body),
		}
		if strings.TrimSpace(*issueID) != "" {
			reqBody["issue_id"] = strings.TrimSpace(*issueID)
		}
		data, code, err := doReq(http.MethodPost, "/api/diagnosis/jobs/"+url.PathEscape(strings.TrimSpace(*id))+"/human-guidance", reqBody)
		if err != nil {
			return err
		}
		return printResp(data, code)
	case "cancel":
		if strings.TrimSpace(*id) == "" {
			return errors.New("issue cancel requires --id")
		}
		data, code, err := doReq(http.MethodPost, "/api/diagnosis/jobs/"+url.PathEscape(strings.TrimSpace(*id))+"/cancel", map[string]interface{}{})
		if err != nil {
			return err
		}
		return printResp(data, code)
	case "rerun":
		if strings.TrimSpace(*id) == "" {
			return errors.New("issue rerun requires --id")
		}
		data, code, err := doReq(http.MethodPost, "/api/diagnosis/squad-tasks/"+url.PathEscape(strings.TrimSpace(*id))+"/retry", map[string]interface{}{
			"guidance": strings.TrimSpace(*guidance),
		})
		if err != nil {
			return err
		}
		return printResp(data, code)
	default:
		return fmt.Errorf("unknown issue action %q (supported: search, get, runs, run-messages, create, comment, cancel, rerun)", action)
	}
}
