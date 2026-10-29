package manager

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/logdata"
	"dist-log-analyzer/internal/model"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

var analysisDownloadKey = func() []byte {
	b := make([]byte, 32)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return b
}()

func (s *Server) handleClientLogAnalyses(w http.ResponseWriter, r *http.Request, parts []string, rt model.DiagnosisRuntime) {
	if r.Method == "POST" && len(parts) == 0 {
		var body struct {
			JobID             string             `json:"job_id"`
			RunID             string             `json:"run_id"`
			MaterializationID string             `json:"materialization_id"`
			Result            logdata.ScanResult `json:"result"`
		}
		if e := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&body); e != nil {
			diagnosisError(w, e)
			return
		}
		j, e := s.store.GetDiagnosis(body.JobID)
		if e != nil {
			diagnosisError(w, e)
			return
		}
		if _, e := s.diagnosisOwner(j); e != nil {
			http.Error(w, e.Error(), 403)
			return
		}
		run, e := s.validateActiveRun(j, body.RunID, rt)
		if e != nil {
			http.Error(w, e.Error(), 403)
			return
		}
		mat := j.Materializations[body.MaterializationID]
		if mat == nil || mat.RunID != run.ID || mat.RuntimeID != rt.ID || !mat.Manifest.Complete || body.Result.SourceSHA256 != mat.Manifest.ContentSHA256 || body.Result.TotalBytes != mat.Manifest.ContentSize || body.Result.BytesScanned > body.Result.TotalBytes || body.Result.ResultBytes < 0 || body.Result.ResultBytes > logdata.Quota() {
			http.Error(w, "invalid analysis source/coverage", 400)
			return
		}
		issue := diagnosis.Issue(j, run.IssueID)
		if issue == nil || !diagnosis.IsFileAllowedForIssue(j, issue, mat.Manifest.FileID) {
			http.Error(w, "scope denied", 403)
			return
		}
		if normalized, e := logdata.BoundOptions(body.Result.Options, j.WindowStart, j.WindowEnd); e != nil || normalized.StartTime != body.Result.Options.StartTime || normalized.EndTime != body.Result.Options.EndTime {
			http.Error(w, "analysis window is not normalized to the job scope", 400)
			return
		}
		if body.Result.MatchCount < 0 || body.Result.LinesScanned < 0 || body.Result.BytesScanned < 0 || body.Result.ScanComplete && body.Result.BytesScanned != body.Result.TotalBytes || body.Result.MatchCountExact && (!body.Result.ScanComplete || body.Result.UnparsedRecords != 0) || body.Result.ResultSetComplete && !body.Result.MatchCountExact {
			http.Error(w, "inconsistent scan completeness", 400)
			return
		}
		if len(body.Result.ResultSHA256) != 64 {
			http.Error(w, "result hash required", 400)
			return
		}
		record := model.LogAnalysisRecord{ID: diagnosis.ID("analysis-"), IssueID: run.IssueID, RunID: run.ID, File: mat.Manifest.FileID, MaterializationID: body.MaterializationID, SourceVersion: mat.Manifest.SourceVersion, ResultKey: body.Result.ResultSHA256, Result: body.Result, Execution: "native_client_reported", CreatedAt: time.Now().UTC()}
		if e = s.recordLogAnalysis(j.ID, run.ID, rt.ID, &record); e != nil {
			diagnosisError(w, e)
			return
		}
		diagnosisJSON(w, 200, record)
		return
	}
	if r.Method == "PUT" && len(parts) == 1 {
		j, e := s.store.GetDiagnosis(r.Header.Get("X-Job-ID"))
		if e != nil {
			diagnosisError(w, e)
			return
		}
		for _, record := range j.LogAnalyses {
			if record.ID != parts[0] {
				continue
			}
			if _, e = s.validateActiveRun(j, record.RunID, rt); e != nil {
				http.Error(w, e.Error(), 403)
				return
			}
			if e = s.saveAnalysisDataset(r.Context(), record.ResultKey, r.Body, record.Result); e != nil {
				diagnosisError(w, e)
				return
			}
			e = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
				if _, e := s.validateActiveRun(job, record.RunID, rt); e != nil {
					return e
				}
				for i := range job.LogAnalyses {
					if job.LogAnalyses[i].ID == record.ID {
						job.LogAnalyses[i].DatasetAvailable = true
					}
				}
				return nil
			})
			if e != nil {
				diagnosisError(w, e)
				return
			}
			diagnosisJSON(w, 200, map[string]bool{"ok": true})
			return
		}
		http.NotFound(w, r)
		return
	}
	w.WriteHeader(405)
}
func (s *Server) handleUserLogAnalysis(w http.ResponseWriter, r *http.Request, j *model.DiagnosisJob, id string, u *model.User) {
	if r.Method != "GET" {
		w.WriteHeader(405)
		return
	}
	for _, a := range j.LogAnalyses {
		if a.ID != id {
			continue
		}
		if !a.DatasetAvailable {
			http.Error(w, "dataset not uploaded", 409)
			return
		}
		payload, _ := json.Marshal([]any{u.Username, j.ID, id, time.Now().Add(5 * time.Minute).Unix(), s.cfg.DataDir})
		body := base64.RawURLEncoding.EncodeToString(payload)
		mac := hmac.New(sha256.New, analysisDownloadKey)
		mac.Write([]byte(body))
		ticket := body + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
		diagnosisJSON(w, 200, map[string]string{"url": "/api/diagnosis/log-analysis-download?ticket=" + ticket})
		return
	}
	http.NotFound(w, r)
}
func (s *Server) handleLogAnalysisDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "HEAD" {
		w.WriteHeader(405)
		return
	}
	parts := strings.Split(r.URL.Query().Get("ticket"), ".")
	if len(parts) != 2 {
		http.Error(w, "invalid download ticket", 403)
		return
	}
	sig, e := base64.RawURLEncoding.DecodeString(parts[1])
	mac := hmac.New(sha256.New, analysisDownloadKey)
	mac.Write([]byte(parts[0]))
	if e != nil || !hmac.Equal(sig, mac.Sum(nil)) {
		http.Error(w, "invalid download ticket", 403)
		return
	}
	payload, e := base64.RawURLEncoding.DecodeString(parts[0])
	var fields []json.RawMessage
	if e != nil || json.Unmarshal(payload, &fields) != nil || len(fields) != 5 {
		http.Error(w, "invalid download ticket", 403)
		return
	}
	var user, job, id, root string
	var expiry int64
	_ = json.Unmarshal(fields[0], &user)
	_ = json.Unmarshal(fields[1], &job)
	_ = json.Unmarshal(fields[2], &id)
	_ = json.Unmarshal(fields[3], &expiry)
	_ = json.Unmarshal(fields[4], &root)
	if expiry < time.Now().Unix() || root != s.cfg.DataDir {
		http.Error(w, "expired download ticket", 403)
		return
	}
	u, e := s.store.GetUserByUsername(user)
	j, je := s.store.GetDiagnosis(job)
	if e != nil || je != nil || u.Status != "active" || u.Role == "guest" || !s.canViewDiagnosis(u, j) || !s.canUserAccessArchive(u, j.ArchiveID) {
		http.Error(w, "access revoked", 403)
		return
	}
	for _, a := range j.LogAnalyses {
		if a.ID != id || !a.DatasetAvailable {
			continue
		}
		path, e := logdata.ResultPath(s.logAnalysisDir(), a.ResultKey)
		if e != nil {
			diagnosisError(w, e)
			return
		}
		f, e := os.Open(path)
		if e != nil {
			http.Error(w, "cached dataset expired; rerun analysis", 410)
			return
		}
		defer f.Close()
		info, e := f.Stat()
		if e != nil {
			diagnosisError(w, e)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.jsonl"`, id))
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, id+".jsonl", info.ModTime(), f)
		return
	}
	diagnosisError(w, errors.New("analysis not found"))
}
