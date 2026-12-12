package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testAuthServer(t *testing.T) (*Server, *ConfigManager, string) {
	t.Helper()
	dir := t.TempDir()
	cm, err := newConfigManager(dir)
	if err != nil {
		t.Fatalf("newConfigManager: %v", err)
	}
	st, err := newStore(filepath.Join(dir, "emails"))
	if err != nil {
		t.Fatalf("newStore: %v", err)
	}
	return newServer(cm, st, nil, nil, nil, nil), cm, dir
}

func authRequest(s *Server, method, path, body, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.AddCookie(&http.Cookie{Name: "md_token", Value: token})
	}
	rec := httptest.NewRecorder()
	s.handleAPI(rec, req)
	return rec
}

func TestPasswordlessLoginAllowsUnauthenticatedRequests(t *testing.T) {
	s, cm, _ := testAuthServer(t)

	if rec := authRequest(s, http.MethodGet, "/api/bootstrap", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bootstrap before enabling status = %d, want 401", rec.Code)
	}
	if err := cm.Update(func(c *Config) error {
		c.PasswordlessLogin = true
		return nil
	}); err != nil {
		t.Fatalf("enable passwordless login: %v", err)
	}

	rec := authRequest(s, http.MethodGet, "/api/bootstrap", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("bootstrap after enabling status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	var response struct {
		Data struct {
			PasswordlessLogin bool `json:"passwordless_login"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode bootstrap: %v", err)
	}
	if !response.Data.PasswordlessLogin {
		t.Fatal("bootstrap should expose enabled passwordless login")
	}
}

func TestSecuritySettingsTogglePasswordlessLogin(t *testing.T) {
	s, cm, _ := testAuthServer(t)
	token := "test-token"
	s.mu.Lock()
	s.sessions[token] = time.Now().Add(time.Hour)
	s.mu.Unlock()

	rec := authRequest(s, http.MethodPut, "/api/settings/security",
		`{"current_key":"admin123","new_key":"new-secret","passwordless_login":true}`, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable request status = %d; body = %s", rec.Code, rec.Body.String())
	}
	if !cm.Get().PasswordlessLogin {
		t.Fatal("passwordless login should be enabled")
	}
	if !cm.CheckLoginKey("new-secret") {
		t.Fatal("new login key should still be saved")
	}

	// 旧客户端修改密钥时不会携带 passwordless_login，不能因此把免密模式关掉。
	rec = authRequest(s, http.MethodPut, "/api/settings/security",
		`{"current_key":"new-secret","new_key":"another-secret"}`, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy key update status = %d; body = %s", rec.Code, rec.Body.String())
	}
	if !cm.Get().PasswordlessLogin {
		t.Fatal("legacy key update must preserve passwordless login setting")
	}
}

func TestDisablingPasswordlessLoginRestoresAuthentication(t *testing.T) {
	s, cm, dir := testAuthServer(t)
	if err := cm.Update(func(c *Config) error {
		c.PasswordlessLogin = true
		return nil
	}); err != nil {
		t.Fatalf("enable passwordless login: %v", err)
	}

	// 当前处于免密模式，因此不需要会话也能关闭该模式。
	rec := authRequest(s, http.MethodPut, "/api/settings/security", `{"passwordless_login":false}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("disable request status = %d; body = %s", rec.Code, rec.Body.String())
	}
	if cm.IsPasswordlessLogin() {
		t.Fatal("passwordless login should be disabled")
	}
	if rec := authRequest(s, http.MethodGet, "/api/bootstrap", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bootstrap after disabling status = %d, want 401", rec.Code)
	}

	reloaded, err := newConfigManager(dir)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if reloaded.IsPasswordlessLogin() {
		t.Fatal("disabled setting should persist after reload")
	}
}
