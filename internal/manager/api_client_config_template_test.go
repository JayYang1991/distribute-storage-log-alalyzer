package manager

import (
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"testing"
)

func TestClientConfigTemplate(t *testing.T) {
	s, _ := diagnosisServer(t)
	path := "client-packages/config-template"
	if w := diagnosisRequest(s, "GET", path, "", nil); w.Code != 401 {
		t.Fatal(w.Code)
	}
	defaults := diagnosisRequest(s, "GET", path, "admin-token", nil)
	if defaults.Code != 200 {
		t.Fatal(defaults.Body.String())
	}
	var value map[string]interface{}
	if err := json.Unmarshal(defaults.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	if value["default_executor"] != "opencode" || value["manager_url"] != nil {
		t.Fatal(value)
	}
	s.store.SaveUser(&model.User{Username: "template-user", Role: "user", Status: "active"})
	s.sessions.Store("template-user-token", "template-user")
	if w := diagnosisRequest(s, "PUT", path, "template-user-token", value); w.Code != 403 {
		t.Fatalf("non-admin write: %d %s", w.Code, w.Body.String())
	}
	value["max_concurrency"] = float64(8)
	if w := diagnosisRequest(s, "PUT", path, "admin-token", value); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	// Read from persistent storage independently of the HTTP handler.
	saved, err := s.store.GetClientConfigTemplate()
	if err != nil {
		t.Fatal(err)
	}
	var persisted map[string]interface{}
	json.Unmarshal(saved, &persisted)
	if persisted["max_concurrency"] != float64(8) {
		t.Fatal(persisted)
	}
	read := diagnosisRequest(s, "GET", path, "template-user-token", nil)
	json.Unmarshal(read.Body.Bytes(), &persisted)
	if read.Code != 200 || persisted["max_concurrency"] != float64(8) {
		t.Fatal(read.Body.String())
	}
	for _, bad := range []interface{}{
		map[string]interface{}{"manager_url": "https://override.invalid", "executors": value["executors"]},
		map[string]interface{}{"typo": true},
		map[string]interface{}{"executors": []interface{}{map[string]interface{}{"id": "bad", "kind": "unknown"}}},
		map[string]interface{}{"max_concurrency": -1},
		[]string{"not-an-object"},
	} {
		if w := diagnosisRequest(s, "PUT", path, "admin-token", bad); w.Code != 400 {
			t.Fatalf("accepted invalid config %+v: %d %s", bad, w.Code, w.Body.String())
		}
	}
	after, _ := s.store.GetClientConfigTemplate()
	if string(after) != string(saved) {
		t.Fatal("invalid writes modified saved template")
	}
}
