package manager

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/clientupdate"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/fsutil"
	"dist-log-analyzer/internal/model"
)

const (
	maxClientUpgradeEvents = 100
	maxClientLogTailBytes  = 24 * 1024
)

func appendClientUpgradeEvent(up *model.ClientUpgrade, source, stage, level, message string) {
	if up == nil {
		return
	}
	msg := strings.TrimSpace(message)
	if len(msg) > 1000 {
		msg = msg[:997] + "..."
	}
	evt := model.ClientUpgradeEvent{
		At:      time.Now().UTC(),
		Source:  source,
		Stage:   stage,
		Level:   level,
		Message: msg,
	}
	up.Events = append(up.Events, evt)
	if len(up.Events) > maxClientUpgradeEvents {
		up.Events = append([]model.ClientUpgradeEvent(nil), up.Events[len(up.Events)-maxClientUpgradeEvents:]...)
	}
}

func trimClientLogTail(raw string) string {
	trimmed := strings.TrimRight(raw, "\r\n")
	if len(trimmed) > maxClientLogTailBytes {
		cut := trimmed[len(trimmed)-maxClientLogTailBytes:]
		if idx := strings.IndexByte(cut, '\n'); idx >= 0 && idx+1 < len(cut) {
			cut = cut[idx+1:]
		}
		return cut
	}
	return trimmed
}

// normalizeClientVersion strips whitespace and optional leading 'v' for canonical comparison.
func normalizeClientVersion(v string) string {
	return strings.TrimPrefix(strings.TrimSpace(v), "v")
}

// clientVersionsMatch compares two client version strings with optional 'v' tolerance while strictly comparing commit ID / suffixes.
func clientVersionsMatch(v1, v2 string) bool {
	n1, n2 := normalizeClientVersion(v1), normalizeClientVersion(v2)
	if n1 == "" || n2 == "" {
		return false
	}
	return n1 == n2
}

type cachedClientRelease struct {
	path    string
	size    int64
	modTime time.Time
	release model.ClientRelease
	err     error
}

func (s *Server) latestClientRelease(platform string) (model.ClientRelease, string, error) {
	target := strings.ReplaceAll(platform, "/", "-")
	if !clientupdate.ValidTarget(target) {
		return model.ClientRelease{}, "", fmt.Errorf("unsupported platform")
	}
	ext := ".tar.gz"
	if strings.HasPrefix(target, "windows-") {
		ext = ".zip"
	}
	file, fi, err := s.searchClientPackageFile("agent-cli-" + target + ext)
	if err != nil {
		return model.ClientRelease{}, "", err
	}
	if fi != nil {
		s.clientReleaseCacheMu.RLock()
		cached, ok := s.clientReleaseCache[target]
		s.clientReleaseCacheMu.RUnlock()
		if ok && cached.path == file && cached.size == fi.Size() && cached.modTime.Equal(fi.ModTime()) {
			return cached.release, file, cached.err
		}
	}
	release, err := clientupdate.Inspect(file, target, nil)
	if fi != nil {
		s.clientReleaseCacheMu.Lock()
		if s.clientReleaseCache == nil {
			s.clientReleaseCache = make(map[string]cachedClientRelease)
		}
		s.clientReleaseCache[target] = cachedClientRelease{
			path:    file,
			size:    fi.Size(),
			modTime: fi.ModTime(),
			release: release,
			err:     err,
		}
		s.clientReleaseCacheMu.Unlock()
	}
	return release, file, err
}

// Persisted records only carry current upgrade state;
// the currently published release is calculated from validated (and cached) server packages.
func (s *Server) decorateClientVersions(runtimes []model.DiagnosisRuntime) {
	releases := map[string]model.ClientRelease{}
	for i := range runtimes {
		rt := &runtimes[i]
		release, ok := releases[rt.Platform]
		if !ok {
			release, _, _ = s.latestClientRelease(rt.Platform)
			releases[rt.Platform] = release
		}
		rt.LatestClientVersion = release.Version
		rt.UpgradeAvailable = release.Version != "" && !clientVersionsMatch(release.Version, rt.ClientVersion)
	}
}

func (s *Server) handleClientUpgradeDispatch(w http.ResponseWriter, r *http.Request, u *model.User) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	var body struct {
		RuntimeIDs []string `json:"runtime_ids"`
		All        bool     `json:"all"`
	}
	if err := diagnosisDecode(w, r, &body); err != nil {
		diagnosisError(w, err)
		return
	}
	if (body.All && len(body.RuntimeIDs) > 0) || (!body.All && len(body.RuntimeIDs) == 0) || len(body.RuntimeIDs) > 1000 {
		http.Error(w, "select runtimes or all", 400)
		return
	}
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()
	runtimes, err := s.store.ListDiagnosisRuntimes()
	if err != nil {
		diagnosisError(w, err)
		return
	}
	selected := map[string]bool{}
	for _, id := range body.RuntimeIDs {
		selected[id] = true
	}
	type result struct {
		ID      string `json:"id"`
		Status  string `json:"status"`
		Message string `json:"message,omitempty"`
	}
	results := []result{}
	type preparedRelease struct {
		release model.ClientRelease
		source  string
		err     error
		frozen  bool
	}
	prepared := map[string]*preparedRelease{}
	for _, rt := range runtimes {
		if !body.All && !selected[rt.ID] {
			continue
		}
		delete(selected, rt.ID)
		skip := func(message string) {
			results = append(results, result{rt.ID, "skipped", message})
			log.Printf("[ClientUpgrade] stage=dispatch_item actor=%s runtime=%s status=skipped message=%q", u.Username, rt.ID, message)
		}
		if !rt.Approved {
			skip("客户端未批准")
			continue
		}
		if !rt.AutoUpgrade {
			skip("旧客户端不支持自动升级，请先手动安装支持升级协议的版本")
			continue
		}
		if rt.Upgrade.Active() {
			skip("已有升级任务")
			continue
		}
		candidate := prepared[rt.Platform]
		if candidate == nil {
			candidate = &preparedRelease{}
			candidate.release, candidate.source, candidate.err = s.latestClientRelease(rt.Platform)
			prepared[rt.Platform] = candidate
		}
		release, source := candidate.release, candidate.source
		if candidate.err != nil {
			skip("没有有效的升级包及版本清单")
			continue
		}
		if clientVersionsMatch(release.Version, rt.ClientVersion) {
			skip("已运行服务器版本")
			continue
		}
		if !candidate.frozen {
			candidate.err = s.freezeClientRelease(source, release)
			candidate.frozen = candidate.err == nil
		}
		if candidate.err != nil {
			results = append(results, result{rt.ID, "failed", candidate.err.Error()})
			log.Printf("[ClientUpgrade] stage=dispatch_item actor=%s runtime=%s status=failed message=%q", u.Username, rt.ID, candidate.err.Error())
			continue
		}

		now := time.Now().UTC()
		rt.Upgrade = &model.ClientUpgrade{ID: diagnosis.ID("upgrade-"), Release: release, PreviousVersion: rt.ClientVersion, Status: "queued", RequestedAt: now, UpdatedAt: now}
		appendClientUpgradeEvent(rt.Upgrade, "manager", "dispatch_queued", "info", fmt.Sprintf("管理员 %s 下发升级指令：%s -> %s (sha256=%s)", u.Username, rt.ClientVersion, release.Version, release.SHA256))
		if err = s.store.SaveDiagnosisRuntime(rt); err != nil {
			diagnosisError(w, err)
			return
		}
		results = append(results, result{rt.ID, "queued", "等待客户端空闲后升级"})
		log.Printf("[ClientUpgrade] stage=dispatch_queued actor=%s runtime=%s upgrade_id=%s from=%s to=%s sha256=%s", u.Username, rt.ID, rt.Upgrade.ID, rt.ClientVersion, release.Version, release.SHA256)
		s.RecordAuditLog(r, u, "diagnosis", "upgrade_client", rt.ID, rt.Name, "分发客户端版本 "+release.Version, "success", "", 0)
	}
	for id := range selected {
		results = append(results, result{id, "skipped", "客户端不存在"})
		log.Printf("[ClientUpgrade] stage=dispatch_item actor=%s runtime=%s status=skipped message=%q", u.Username, id, "客户端不存在")
	}
	queuedCount, skippedCount, failedCount := 0, 0, 0
	for _, item := range results {
		switch item.Status {
		case "queued":
			queuedCount++
		case "skipped":
			skippedCount++
		case "failed":
			failedCount++
		}
	}
	log.Printf("[ClientUpgrade] stage=dispatch actor=%s queued=%d skipped=%d failed=%d", u.Username, queuedCount, skippedCount, failedCount)
	diagnosisJSON(w, 200, map[string]interface{}{"results": results})
}

// applyClientUpgradeReport accepts only reports belonging to the authenticated
// runtime's current instruction. Terminal results cannot regress on retries.
func applyClientUpgradeReport(rt *model.DiagnosisRuntime, report *model.ClientUpgradeReport) {
	if report != nil && rt != nil && rt.Upgrade != nil && report.ID == rt.Upgrade.ID && strings.TrimSpace(report.LogTail) != "" {
		rt.Upgrade.ClientLogTail = trimClientLogTail(report.LogTail)
	}
	transitioned, fromStatus, rejectReason := applyClientUpgradeReportWithResult(rt, report)
	if report == nil {
		return
	}
	currentID := ""
	currentStatus := ""
	targetVersion := ""
	prevVersion := ""
	if rt != nil && rt.Upgrade != nil {
		currentID = rt.Upgrade.ID
		currentStatus = rt.Upgrade.Status
		targetVersion = rt.Upgrade.Release.Version
		prevVersion = rt.Upgrade.PreviousVersion
	}
	rtID := ""
	rtVersion := ""
	if rt != nil {
		rtID = rt.ID
		rtVersion = rt.ClientVersion
	}
	if rejectReason != "" {
		log.Printf("[ClientUpgrade][WARN] stage=report_ignored runtime=%s upgrade_id=%s report_id=%s current_status=%s report_status=%s rt_version=%s target_version=%s prev_version=%s reason=%s",
			rtID, currentID, report.ID, currentStatus, report.Status, rtVersion, targetVersion, prevVersion, rejectReason)
		if rt != nil && rt.Upgrade != nil {
			appendClientUpgradeEvent(rt.Upgrade, "manager", "report_ignored", "warn", fmt.Sprintf("忽略客户端状态上报 (%s -> %s, report_id=%s, version=%s): %s", currentStatus, report.Status, report.ID, rtVersion, rejectReason))
		}
		return
	}
	if transitioned {
		log.Printf("[ClientUpgrade] stage=status_changed runtime=%s upgrade_id=%s from_status=%s to_status=%s rt_version=%s message=%q",
			rtID, currentID, fromStatus, currentStatus, rtVersion, rt.Upgrade.Message)
		lvl := "info"
		if currentStatus == "failed" || currentStatus == "rolled_back" {
			lvl = "error"
		}
		detail := fmt.Sprintf("状态变更：%s -> %s (version=%s)", fromStatus, currentStatus, rtVersion)
		if rt.Upgrade.Message != "" {
			detail += " · " + rt.Upgrade.Message
		}
		appendClientUpgradeEvent(rt.Upgrade, "client", "status_changed", lvl, detail)
	}
}

func applyClientUpgradeReportWithResult(rt *model.DiagnosisRuntime, report *model.ClientUpgradeReport) (transitioned bool, fromStatus string, rejectReason string) {
	if report == nil {
		return false, "", ""
	}
	if rt == nil || rt.Upgrade == nil {
		return false, "", "no_active_upgrade"
	}
	if report.ID != rt.Upgrade.ID {
		return false, rt.Upgrade.Status, "upgrade_id_mismatch"
	}
	if !rt.Upgrade.Active() && !(rt.Upgrade.Status == "succeeded" && report.Status == "rolled_back") {
		if rt.Upgrade.Status == report.Status {
			return false, rt.Upgrade.Status, ""
		}
		return false, rt.Upgrade.Status, "terminal_state_immutable"
	}
	if (rt.Upgrade.Status == "queued" || rt.Upgrade.Status == "installing") && report.FromVersion != "" && len(report.FromVersion) <= 80 {
		// The runtime may have rolled back locally after this instruction was queued.
		// Only accept its actual source version before the candidate is confirmed.
		if report.Status == "installing" && clientVersionsMatch(report.FromVersion, rt.ClientVersion) || report.Status == "verifying" && clientVersionsMatch(rt.ClientVersion, rt.Upgrade.Release.Version) || (report.Status == "failed" || report.Status == "rolled_back") && clientVersionsMatch(report.FromVersion, rt.ClientVersion) {
			rt.Upgrade.PreviousVersion = report.FromVersion
		}
	}
	switch report.Status {
	case "installing":
		if rt.Upgrade.Status != "queued" {
			return false, rt.Upgrade.Status, "installing_requires_queued"
		}
	case "verifying":
		if !clientVersionsMatch(rt.ClientVersion, rt.Upgrade.Release.Version) {
			return false, rt.Upgrade.Status, "verifying_version_mismatch"
		}
	case "succeeded":
		if !clientVersionsMatch(rt.ClientVersion, rt.Upgrade.Release.Version) {
			return false, rt.Upgrade.Status, "succeeded_version_mismatch"
		}
	case "rolled_back", "failed":
		if !clientVersionsMatch(rt.ClientVersion, rt.Upgrade.PreviousVersion) {
			return false, rt.Upgrade.Status, "rollback_or_failed_version_mismatch"
		}
	default:
		return false, rt.Upgrade.Status, "unknown_report_status"
	}
	fromStatus = rt.Upgrade.Status
	rt.Upgrade.Status = report.Status
	rt.Upgrade.Message = report.Message
	if len(rt.Upgrade.Message) > 2000 {
		rt.Upgrade.Message = rt.Upgrade.Message[:2000]
	}
	rt.Upgrade.UpdatedAt = time.Now().UTC()
	return true, fromStatus, ""
}

func (s *Server) recordPackageEvent(rtID, stage, level, msg string) {
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()
	latest, err := s.store.GetDiagnosisRuntime(rtID)
	if err != nil || latest.Upgrade == nil {
		return
	}
	appendClientUpgradeEvent(latest.Upgrade, "manager", stage, level, msg)
	latest.Upgrade.UpdatedAt = time.Now().UTC()
	_ = s.store.SaveDiagnosisRuntime(latest)
}

func (s *Server) handleClientUpgradePackage(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime, parts []string) {
	if r.Method != http.MethodGet {
		w.WriteHeader(405)
		return
	}
	if len(parts) != 2 || rt.Upgrade == nil || !rt.Upgrade.Active() || parts[1] != rt.Upgrade.ID {
		reason := "invalid_request"
		if len(parts) != 2 {
			reason = "invalid_path"
		} else if rt.Upgrade == nil {
			reason = "no_upgrade"
		} else if !rt.Upgrade.Active() {
			reason = "upgrade_not_active:" + rt.Upgrade.Status
		} else if parts[1] != rt.Upgrade.ID {
			reason = "upgrade_id_mismatch"
		}
		requestedID := ""
		if len(parts) >= 2 {
			requestedID = parts[1]
		}
		log.Printf("[ClientUpgrade][WARN] stage=package_rejected runtime=%s requested_id=%s reason=%s", rt.ID, requestedID, reason)
		s.recordPackageEvent(rt.ID, "package_rejected", "warn", fmt.Sprintf("拒绝下载升级包 (requested_id=%s): %s", requestedID, reason))
		http.NotFound(w, r)
		return
	}
	file := filepath.Join(s.getPrimaryClientPackagesDir(), "upgrades", rt.Upgrade.Release.SHA256)
	fi, statErr := os.Stat(file)
	if statErr != nil {
		log.Printf("[ClientUpgrade][WARN] stage=package_missing runtime=%s upgrade_id=%s sha256=%s err=%v", rt.ID, rt.Upgrade.ID, rt.Upgrade.Release.SHA256, statErr)
		s.recordPackageEvent(rt.ID, "package_missing", "error", fmt.Sprintf("升级包文件缺失 (sha256=%s): %v", rt.Upgrade.Release.SHA256, statErr))
		http.NotFound(w, r)
		return
	}
	log.Printf("[ClientUpgrade] stage=package_served runtime=%s upgrade_id=%s version=%s sha256=%s size=%d", rt.ID, rt.Upgrade.ID, rt.Upgrade.Release.Version, rt.Upgrade.Release.SHA256, fi.Size())
	s.recordPackageEvent(rt.ID, "package_served", "info", fmt.Sprintf("客户端开始下载升级包 %s (%d 字节, sha256=%s)", rt.Upgrade.Release.Version, fi.Size(), rt.Upgrade.Release.SHA256))
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, file)
}

func (s *Server) handleRuntimeUpgradeLogsGet(w http.ResponseWriter, r *http.Request, runtimeID string, u *model.User) {
	s.diagnosisMu.Lock()
	rt, err := s.store.GetDiagnosisRuntime(runtimeID)
	s.diagnosisMu.Unlock()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	now := time.Now().UTC()
	rt.Online = !rt.LastSeen.IsZero() && now.Sub(rt.LastSeen) <= 90*time.Second
	rts := []model.DiagnosisRuntime{rt}
	s.decorateClientVersions(rts)
	rt = rts[0]

	var events []model.ClientUpgradeEvent
	clientLogTail := ""
	if rt.Upgrade != nil {
		events = rt.Upgrade.Events
		clientLogTail = rt.Upgrade.ClientLogTail
	}

	diagnosisJSON(w, 200, map[string]interface{}{
		"id":                    rt.ID,
		"name":                  rt.Name,
		"online":                rt.Online,
		"platform":              rt.Platform,
		"auto_upgrade":          rt.AutoUpgrade,
		"client_version":        rt.ClientVersion,
		"latest_client_version": rt.LatestClientVersion,
		"upgrade_available":     rt.UpgradeAvailable,
		"upgrade":               rt.Upgrade,
		"events":                events,
		"client_log_tail":       clientLogTail,
	})
}

func (s *Server) handleClientUpgradeReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	var report model.ClientUpgradeReport
	if err := diagnosisDecode(w, r, &report); err != nil {
		diagnosisError(w, err)
		return
	}
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()
	rt, err := s.authenticateDiagnosisRuntime(r)
	if err != nil || !rt.Approved {
		http.Error(w, "runtime unavailable", 403)
		return
	}
	applyClientUpgradeReport(&rt, &report)
	if err = s.store.SaveDiagnosisRuntime(rt); err != nil {
		diagnosisError(w, err)
		return
	}
	diagnosisJSON(w, 200, rt.Upgrade)
}

func (s *Server) freezeClientRelease(source string, release model.ClientRelease) error {
	dir := filepath.Join(s.getPrimaryClientPackagesDir(), "upgrades")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".release-")
	if err != nil {
		return err
	}
	name := temp.Name()
	temp.Close()
	defer os.Remove(name)
	if err = fsutil.CopyFile(source, name, 0755); err != nil {
		return err
	}
	digest, _, err := clientupdate.Digest(name)
	if err != nil {
		return err
	}
	if digest != release.SHA256 {
		return fmt.Errorf("package changed during dispatch; retry")
	}
	frozen := filepath.Join(dir, release.SHA256)
	// Replace a damaged previous snapshot with the verified source, without
	// exposing partial writes to an already downloading client.
	return os.Rename(name, frozen)
}
