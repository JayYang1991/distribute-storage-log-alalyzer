package manager

import (
	"encoding/json"
	"net/http"
)

// APIResponse 统一 API 响应报文规范
type APIResponse struct {
	Code    int         `json:"code,omitempty"`
	Status  string      `json:"status"` // "ok" 或 "error"
	Message string      `json:"message,omitempty"`
	Data    interface{} `json:"data,omitempty"`
}

// writeJSON 统一输出 JSON 格式响应
func writeJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

// writeError 统一输出标准错误响应
func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(APIResponse{
		Code:    status,
		Status:  "error",
		Message: message,
	})
}

// writeSuccess 统一输出标准成功响应
func writeSuccess(w http.ResponseWriter, message string, data ...interface{}) {
	resp := APIResponse{
		Code:    http.StatusOK,
		Status:  "ok",
		Message: message,
	}
	if len(data) > 0 {
		resp.Data = data[0]
	}
	writeJSON(w, http.StatusOK, resp)
}
