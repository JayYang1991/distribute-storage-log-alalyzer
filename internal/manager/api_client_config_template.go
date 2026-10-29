package manager

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"dist-log-analyzer/internal/agentcli"
	"dist-log-analyzer/internal/model"
)

const defaultClientConfigTemplate = `{"state_dir":"state","default_executor":"opencode","executors":[{"id":"opencode","name":"Local OpenCode","kind":"opencode","command":"opencode"}]}`

func (s *Server) handleClientConfigTemplate(w http.ResponseWriter, r *http.Request) {
	u, err := s.authenticate(r)
	if err != nil {
		http.Error(w, "需要有效登录凭据", 401)
		return
	}
	if u.Status != "active" || u.Role == "guest" {
		http.Error(w, "无权访问此功能", 403)
		return
	}
	switch r.Method {
	case http.MethodGet:
		value, err := s.store.GetClientConfigTemplate()
		if err != nil {
			http.Error(w, "读取客户端配置失败", 500)
			return
		}
		if len(value) == 0 {
			value = json.RawMessage(defaultClientConfigTemplate)
		}
		diagnosisJSON(w, 200, value)
	case http.MethodPut:
		if !u.HasPermission(model.PermRuntimeManage) {
			http.Error(w, "缺少此模块的配置变更权限", 403)
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			http.Error(w, "配置内容过大或读取失败", 400)
			return
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(data, &fields) != nil || fields == nil {
			http.Error(w, "配置必须是 JSON 对象", 400)
			return
		}
		if _, exists := fields["manager_url"]; exists {
			http.Error(w, "manager_url 由系统自动生成，请从模板中移除", 400)
			return
		}
		var cfg agentcli.Config
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(&cfg); err != nil {
			http.Error(w, "客户端配置格式错误："+err.Error(), 400)
			return
		}
		cfg.ManagerURL = "http://localhost"
		if err = cfg.Client("config.json", "").Validate(); err != nil {
			http.Error(w, "客户端配置无效："+err.Error(), 400)
			return
		}
		if cfg.MaxConcurrency < 0 || cfg.MaxRetries < 0 {
			http.Error(w, "并发数和重试次数不能为负数", 400)
			return
		}
		if err = s.store.SaveClientConfigTemplate(json.RawMessage(data)); err != nil {
			http.Error(w, "保存客户端配置失败", 500)
			return
		}
		diagnosisJSON(w, 200, map[string]bool{"ok": true})
	default:
		w.Header().Set("Allow", "GET, PUT")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}
