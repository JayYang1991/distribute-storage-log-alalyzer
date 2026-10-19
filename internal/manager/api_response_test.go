package manager

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWriteJSON_SetsHeadersAndEncodes(t *testing.T) {
	w := httptest.NewRecorder()
	payload := map[string]interface{}{"hello": "world"}

	writeJSON(w, http.StatusTeapot, payload)

	if w.Code != http.StatusTeapot {
		t.Errorf("预期状态码 418，实际: %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("预期 Content-Type 为 application/json; charset=utf-8，实际: %s", ct)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应体应为合法 JSON: %v, body: %s", err, w.Body.String())
	}
	if got["hello"] != "world" {
		t.Errorf("响应体内容不符: %v", got)
	}
}

func TestWriteError_PayloadShape(t *testing.T) {
	w := httptest.NewRecorder()
	writeError(w, http.StatusBadRequest, "参数缺失")

	if w.Code != http.StatusBadRequest {
		t.Errorf("预期状态码 400，实际: %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("预期 Content-Type 为 application/json; charset=utf-8，实际: %s", ct)
	}
	var resp APIResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应体应为合法 APIResponse: %v", err)
	}
	if resp.Code != http.StatusBadRequest {
		t.Errorf("预期 Code 回显 400，实际: %d", resp.Code)
	}
	if resp.Status != "error" {
		t.Errorf("预期 Status 为 error，实际: %s", resp.Status)
	}
	if resp.Message != "参数缺失" {
		t.Errorf("预期 Message 为 '参数缺失'，实际: %s", resp.Message)
	}
}

func TestWriteSuccess_WithDataAndWithoutData(t *testing.T) {
	// 1. 不带 data 载荷
	w := httptest.NewRecorder()
	writeSuccess(w, "ok 无数据")
	if w.Code != http.StatusOK {
		t.Errorf("预期状态码 200，实际: %d", w.Code)
	}
	var resp1 APIResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("响应体应为合法 APIResponse: %v", err)
	}
	if resp1.Code != http.StatusOK || resp1.Status != "ok" || resp1.Message != "ok 无数据" {
		t.Errorf("不带 data 的响应载荷不符: %+v", resp1)
	}
	if resp1.Data != nil {
		t.Errorf("不带 data 时 Data 应保持为空，实际: %v", resp1.Data)
	}

	// 2. 带 data 载荷
	w2 := httptest.NewRecorder()
	writeSuccess(w2, "ok 带数据", map[string]string{"k": "v"})
	var resp2 struct {
		Code    int               `json:"code"`
		Status  string            `json:"status"`
		Message string            `json:"message"`
		Data    map[string]string `json:"data"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("响应体应为合法 JSON: %v", err)
	}
	if resp2.Data == nil || resp2.Data["k"] != "v" {
		t.Errorf("带 data 时响应应包含 data 载荷: %+v", resp2)
	}
}
