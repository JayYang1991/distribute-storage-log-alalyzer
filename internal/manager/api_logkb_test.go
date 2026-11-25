package manager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnostictools"
	"dist-log-analyzer/internal/model"
)

func buildTestLogKBTarGz(t *testing.T, genID string, cards []map[string]any, vectors []map[string]any, corruptChecksum bool) []byte {
	t.Helper()
	var cardsBuf, vecBuf bytes.Buffer
	for _, c := range cards {
		line, _ := json.Marshal(c)
		cardsBuf.Write(line)
		cardsBuf.WriteByte('\n')
	}
	for _, v := range vectors {
		line, _ := json.Marshal(v)
		vecBuf.Write(line)
		vecBuf.WriteByte('\n')
	}
	manifestBytes, _ := json.Marshal(map[string]any{
		"format_version": "logkb.bundle/v1",
		"schema_version": "1.0",
		"generation_id":  genID,
		"dimensions":     3,
		"distance":       "cosine",
		"card_count":     len(cards),
		"point_count":    len(vectors),
		"sources":        []map[string]string{{"repo_id": "ceph", "commit": "deadbeef"}},
	})

	files := map[string][]byte{
		"manifest.json":                manifestBytes,
		"cards/cards-000001.jsonl":     cardsBuf.Bytes(),
		"vectors/vectors-000001.jsonl": vecBuf.Bytes(),
	}
	var sumBuf bytes.Buffer
	for _, name := range []string{"manifest.json", "cards/cards-000001.jsonl", "vectors/vectors-000001.jsonl"} {
		sum := sha256.Sum256(files[name])
		hexSum := hex.EncodeToString(sum[:])
		if corruptChecksum && name == "cards/cards-000001.jsonl" {
			hexSum = strings.Repeat("0", 64)
		}
		fmt.Fprintf(&sumBuf, "%s  %s\n", hexSum, name)
	}
	files["checksums.sha256"] = sumBuf.Bytes()

	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	for name, data := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0644,
			Size: int64(len(data)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func uploadTestLogKBBundle(t *testing.T, h http.Handler, token, filename, name, components string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	_ = mw.WriteField("name", name)
	_ = mw.WriteField("components", components)
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/logkb/bundles/upload", &body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestLogKBBundleCRUDAndComponentSearch(t *testing.T) {
	s, _ := diagnosisServer(t)
	token := "admin-token"
	h := s.Handler()

	osdCards := []map[string]any{{
		"card_id": "c-osd-1",
		"module":  "osd",
		"symbol":  "OSD::heartbeat_check",
		"log": map[string]any{
			"raw_format": "osd %d heartbeat timeout from %s",
			"level":      "ERR",
			"template_parts": []map[string]string{
				{"type": "literal", "value": "osd "},
				{"type": "placeholder", "value": "%d"},
				{"type": "literal", "value": " heartbeat timeout from "},
				{"type": "placeholder", "value": "%s"},
			},
		},
		"direct_trigger":       map[string]string{"text": "OSD heartbeat peer check timed out"},
		"candidate_causes":     []map[string]string{{"description": "Network packet loss or peer OSD hung"}},
		"verification_steps":   []map[string]string{{"description": "Check ping latency and osd_heartbeat_grace"}},
		"recovery_suggestions": []string{"Inspect NIC ring buffer and restart stuck OSD"},
	}}
	osdVecs := []map[string]any{{
		"point_id": "p-osd-1",
		"card_id":  "c-osd-1",
		"vectors":  map[string][]float32{"log_text": {1, 0, 0}, "cause_text": {1, 0, 0}},
	}}

	monCards := []map[string]any{{
		"card_id": "c-mon-1",
		"module":  "mon",
		"symbol":  "Elector::expire",
		"log": map[string]any{
			"raw_format": "mon %s election timeout",
			"level":      "WARN",
			"template_parts": []map[string]string{
				{"type": "literal", "value": "mon "},
				{"type": "placeholder", "value": "%s"},
				{"type": "literal", "value": " election timeout"},
			},
		},
		"direct_trigger":     map[string]string{"text": "Monitor paxos election expired"},
		"candidate_causes":   []map[string]string{{"description": "Clock skew or quorum loss"}},
		"verification_steps": []map[string]string{{"description": "Check ceph quorum_status"}},
	}}
	monVecs := []map[string]any{{
		"point_id": "p-mon-1",
		"card_id":  "c-mon-1",
		"vectors":  map[string][]float32{"log_text": {0, 1, 0}, "cause_text": {0, 1, 0}},
	}}

	// 1. Corrupt checksum should be rejected with 400
	badTar := buildTestLogKBTarGz(t, "gen-bad", osdCards, osdVecs, true)
	badRec := uploadTestLogKBBundle(t, h, token, "bad.tar.gz", "Bad KB", `["osd"]`, badTar)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for corrupt checksum, got %d: %s", badRec.Code, badRec.Body.String())
	}

	// 2. Upload OSD and MON bundles
	osdTar := buildTestLogKBTarGz(t, "gen-osd", osdCards, osdVecs, false)
	osdRec := uploadTestLogKBBundle(t, h, token, "osd.tar.gz", "OSD KB", `["osd"]`, osdTar)
	if osdRec.Code != http.StatusOK {
		t.Fatalf("upload osd failed: %d %s", osdRec.Code, osdRec.Body.String())
	}
	var osdAsset model.LogKBBundleAsset
	_ = json.Unmarshal(osdRec.Body.Bytes(), &osdAsset)
	if osdAsset.CardCount != 1 || osdAsset.PointCount != 1 || len(osdAsset.Components) != 1 || osdAsset.Components[0] != "osd" {
		t.Fatalf("unexpected osd asset: %+v", osdAsset)
	}

	monTar := buildTestLogKBTarGz(t, "gen-mon", monCards, monVecs, false)
	monRec := uploadTestLogKBBundle(t, h, token, "mon.tar.gz", "MON KB", `["mon"]`, monTar)
	if monRec.Code != http.StatusOK {
		t.Fatalf("upload mon failed: %d %s", monRec.Code, monRec.Body.String())
	}

	// 3. List bundles
	listReq := httptest.NewRequest(http.MethodGet, "/api/logkb/bundles", nil)
	listReq.Header.Set("Authorization", "Bearer "+token)
	listRec := httptest.NewRecorder()
	h.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list failed: %d", listRec.Code)
	}
	var listResp struct {
		Bundles []model.LogKBBundleAsset `json:"bundles"`
		Total   int                      `json:"total"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &listResp)
	if listResp.Total != 2 {
		t.Fatalf("expected 2 bundles, got %d", listResp.Total)
	}

	// 4. Update OSD bundle component mapping
	putBody, _ := json.Marshal(map[string]any{"components": []string{"osd", "bluestore"}})
	putReq := httptest.NewRequest(http.MethodPut, "/api/logkb/bundles/"+osdAsset.ID, bytes.NewReader(putBody))
	putReq.Header.Set("Authorization", "Bearer "+token)
	putRec := httptest.NewRecorder()
	h.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("update failed: %d %s", putRec.Code, putRec.Body.String())
	}

	// 5. Mock TEI embedding service so vector RRF path executes too
	teiMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"embedding": []float32{1, 0, 0}}},
		})
	}))
	defer teiMock.Close()
	parsedURL, _ := url.Parse(teiMock.URL)
	port, _ := strconv.Atoi(parsedURL.Port())
	_ = s.store.SaveEmbeddingModel(&model.EmbeddingModelAsset{
		ID:         "emb-test",
		Name:       "test-emb",
		Dimensions: 3,
		Status:     "ready",
	})
	_ = s.store.SaveTEIDeployment(&model.TEIDeployment{
		ID:         "tei-test",
		ModelID:    "emb-test",
		BindHost:   parsedURL.Hostname(),
		Port:       port,
		Dimensions: 3,
		Status:     "running",
		UpdatedAt:  time.Now(),
	})

	// 6. Search scoped to osd: should match template + vector and exclude mon
	searchBody, _ := json.Marshal(map[string]any{
		"query":     "osd 12 heartbeat timeout from node-2",
		"component": "osd",
		"top_k":     5,
	})
	searchReq := httptest.NewRequest(http.MethodPost, "/api/logkb/search", bytes.NewReader(searchBody))
	searchReq.Header.Set("Authorization", "Bearer "+token)
	searchRec := httptest.NewRecorder()
	h.ServeHTTP(searchRec, searchReq)
	if searchRec.Code != http.StatusOK {
		t.Fatalf("search failed: %d %s", searchRec.Code, searchRec.Body.String())
	}
	var searchResp struct {
		Hits            []model.LogKBSearchHit      `json:"hits"`
		ScopeCandidates []model.LogKBScopeCandidate `json:"scope_candidates"`
	}
	_ = json.Unmarshal(searchRec.Body.Bytes(), &searchResp)
	if len(searchResp.Hits) != 1 || searchResp.Hits[0].CardID != "c-osd-1" {
		t.Fatalf("expected only c-osd-1 hit, got %+v", searchResp.Hits)
	}
	if len(searchResp.Hits[0].MatchedBy) == 0 || len(searchResp.ScopeCandidates) == 0 {
		t.Fatalf("expected matched_by and scope_candidates, got %+v", searchResp)
	}

	// 7. Disable OSD bundle -> excluded from search
	disableBody, _ := json.Marshal(map[string]any{"enabled": false})
	disReq := httptest.NewRequest(http.MethodPut, "/api/logkb/bundles/"+osdAsset.ID, bytes.NewReader(disableBody))
	disReq.Header.Set("Authorization", "Bearer "+token)
	disRec := httptest.NewRecorder()
	h.ServeHTTP(disRec, disReq)
	if disRec.Code != http.StatusOK {
		t.Fatalf("disable failed: %d", disRec.Code)
	}
	searchReq2 := httptest.NewRequest(http.MethodPost, "/api/logkb/search", bytes.NewReader(searchBody))
	searchReq2.Header.Set("Authorization", "Bearer "+token)
	searchRec2 := httptest.NewRecorder()
	h.ServeHTTP(searchRec2, searchReq2)
	var searchResp2 struct {
		Hits []model.LogKBSearchHit `json:"hits"`
	}
	_ = json.Unmarshal(searchRec2.Body.Bytes(), &searchResp2)
	if len(searchResp2.Hits) != 0 {
		t.Fatalf("expected 0 hits when osd bundle disabled, got %+v", searchResp2.Hits)
	}

	// 8. Delete OSD bundle -> GET returns 404
	delReq := httptest.NewRequest(http.MethodDelete, "/api/logkb/bundles/"+osdAsset.ID, nil)
	delReq.Header.Set("Authorization", "Bearer "+token)
	delRec := httptest.NewRecorder()
	h.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete failed: %d", delRec.Code)
	}
	getReq := httptest.NewRequest(http.MethodGet, "/api/logkb/bundles/"+osdAsset.ID, nil)
	getReq.Header.Set("Authorization", "Bearer "+token)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after delete, got %d", getRec.Code)
	}
}

func TestSquadSearchDiagnosticKnowledgeComponentScoping(t *testing.T) {
	s, _ := diagnosisServer(t)
	token := "admin-token"
	h := s.Handler()

	osdTar := buildTestLogKBTarGz(t, "gen-osd", []map[string]any{{
		"card_id":          "c-osd-1",
		"module":           "osd",
		"log":              map[string]any{"raw_format": "osd timeout"},
		"direct_trigger":   map[string]string{"text": "osd heartbeat timeout"},
		"candidate_causes": []map[string]string{{"description": "osd network stall"}},
	}}, []map[string]any{{
		"point_id": "p-osd", "card_id": "c-osd-1", "vectors": map[string][]float32{"log_text": {1, 0, 0}},
	}}, false)
	monTar := buildTestLogKBTarGz(t, "gen-mon", []map[string]any{{
		"card_id":          "c-mon-1",
		"module":           "mon",
		"log":              map[string]any{"raw_format": "mon timeout"},
		"direct_trigger":   map[string]string{"text": "mon quorum timeout"},
		"candidate_causes": []map[string]string{{"description": "mon clock skew"}},
	}}, []map[string]any{{
		"point_id": "p-mon", "card_id": "c-mon-1", "vectors": map[string][]float32{"log_text": {0, 1, 0}},
	}}, false)

	if rec := uploadTestLogKBBundle(t, h, token, "osd.tar.gz", "OSD", `["osd"]`, osdTar); rec.Code != http.StatusOK {
		t.Fatalf("upload osd: %d", rec.Code)
	}
	if rec := uploadTestLogKBBundle(t, h, token, "mon.tar.gz", "MON", `["mon"]`, monTar); rec.Code != http.StatusOK {
		t.Fatalf("upload mon: %d", rec.Code)
	}

	job := &model.DiagnosisJob{
		ID:   "job-squad-kb",
		Kind: "squad",
		Config: model.DiagnosisConfig{
			Bindings: []model.DiagnosisBinding{
				{AgentID: "member-osd", Component: "osd"},
				{AgentID: "member-mon", Component: "mon"},
			},
		},
		Squad: &model.AgentSquad{
			LeaderAgentID: "leader-1",
		},
	}
	issue := &model.DiagnosisIssue{
		ID:        "issue-osd",
		Kind:      "squad_member",
		AgentID:   "member-osd",
		Component: "osd",
	}

	raw, err := s.structuredArchiveTool(context.Background(), job, issue, nil, nil, diagnostictools.ToolRequest{
		Name:  "search_diagnostic_knowledge",
		Query: "timeout",
	}, "")
	if err != nil {
		t.Fatalf("diagnosisTool failed: %v", err)
	}
	var out struct {
		Count   int `json:"count"`
		Results []struct {
			Key string `json:"key"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal result: %v (%s)", err, raw)
	}
	if out.Count != 1 || len(out.Results) != 1 || out.Results[0].Key != "c-osd-1" {
		t.Fatalf("expected only c-osd-1 for member-osd, got %+v", out)
	}
}

func TestManagerLogKBMacroPrefixSearch(t *testing.T) {
	s, _ := diagnosisServer(t)
	h := s.Handler()
	token := "admin-token"

	tarData := buildTestLogKBTarGz(t, "gen-macro", []map[string]any{{
		"card_id":        "c-macro-1",
		"module":         "osd",
		"symbol":         "storage::Engine::WriteBlock",
		"symbol_aliases": []string{"Engine::WriteBlock", "WriteBlock"},
		"log": map[string]any{
			"raw_format":  "write block %lu failed, rc=%d",
			"error_codes": []string{"ERR_DISK_FULL"},
			"template_parts": []map[string]string{
				{"type": "literal", "value": "write block "},
				{"type": "placeholder", "value": "%lu"},
				{"type": "literal", "value": " failed, rc="},
				{"type": "placeholder", "value": "%d"},
			},
		},
		"direct_trigger":   map[string]string{"text": "disk full"},
		"candidate_causes": []map[string]string{{"description": "disk space exhausted"}},
	}}, []map[string]any{{
		"point_id": "p-macro-1", "card_id": "c-macro-1", "vectors": map[string][]float32{"log_dense": {1, 0, 0}},
	}}, false)

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, _ := mw.CreateFormFile("file", "macro.tar.gz")
	_, _ = part.Write(tarData)
	_ = mw.WriteField("name", "Macro KB")
	_ = mw.WriteField("components", "osd")
	_ = mw.Close()

	upReq := httptest.NewRequest(http.MethodPost, "/api/logkb/bundles/upload", &body)
	upReq.Header.Set("Authorization", "Bearer "+token)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upRec := httptest.NewRecorder()
	h.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusOK {
		t.Fatalf("upload failed: %d %s", upRec.Code, upRec.Body.String())
	}

	searchBody, _ := json.Marshal(map[string]any{
		"query":     "[WriteBlock:142][tid:10293] write block 4096 failed, rc=-5",
		"component": "osd",
		"top_k":     5,
	})
	sReq := httptest.NewRequest(http.MethodPost, "/api/logkb/search", bytes.NewReader(searchBody))
	sReq.Header.Set("Authorization", "Bearer "+token)
	sRec := httptest.NewRecorder()
	h.ServeHTTP(sRec, sReq)
	if sRec.Code != http.StatusOK {
		t.Fatalf("search failed: %d", sRec.Code)
	}
	var resp struct {
		Hits []model.LogKBSearchHit `json:"hits"`
	}
	_ = json.Unmarshal(sRec.Body.Bytes(), &resp)
	if len(resp.Hits) == 0 || resp.Hits[0].CardID != "c-macro-1" {
		t.Fatalf("expected c-macro-1 hit for macro-prefixed query, got %+v", resp.Hits)
	}
}
