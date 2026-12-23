package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testAuthServer(t *testing.T) (*Server, *ConfigManager, string) {
	t.Helper()
	dir := t.TempDir()
	s, cm := openAuthServer(t, dir)
	return s, cm, dir
}

func openAuthServer(t *testing.T, dir string) (*Server, *ConfigManager) {
	t.Helper()
	cm, err := newConfigManager(dir)
	if err != nil {
		t.Fatalf("newConfigManager: %v", err)
	}
	st, err := newStore(filepath.Join(dir, "emails"))
	if err != nil {
		t.Fatalf("newStore: %v", err)
	}
	return newServer(cm, st, nil, nil, nil, nil), cm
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

func authLogin(t *testing.T, s *Server, key string) *http.Cookie {
	t.Helper()
	body, err := json.Marshal(map[string]string{"key": key})
	if err != nil {
		t.Fatalf("encode login body: %v", err)
	}
	rec := authRequest(s, http.MethodPost, "/api/login", string(body), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d; body = %s", rec.Code, rec.Body.String())
	}
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == "md_token" {
			return cookie
		}
	}
	t.Fatal("login response did not set md_token cookie")
	return nil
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
	token := authLogin(t, s, "admin123").Value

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

func TestLoginSessionPersistsAcrossServerRestart(t *testing.T) {
	s, _, dir := testAuthServer(t)
	cookie := authLogin(t, s, "admin123")
	if cookie.MaxAge < int((7 * 24 * time.Hour).Seconds()) {
		t.Fatalf("cookie MaxAge = %d, want at least 7 days", cookie.MaxAge)
	}

	sessionPath := filepath.Join(dir, "sessions.json")
	b, err := os.ReadFile(sessionPath)
	if err != nil {
		t.Fatalf("read sessions file: %v", err)
	}
	var stored sessionFileData
	if err := json.Unmarshal(b, &stored); err != nil {
		t.Fatalf("decode sessions file: %v", err)
	}
	if _, exists := stored.Sessions[cookie.Value]; exists {
		t.Fatal("sessions file must not store the raw cookie token")
	}
	if _, exists := stored.Sessions[sessionTokenKey(cookie.Value)]; !exists {
		t.Fatal("sessions file should contain the token hash")
	}
	info, err := os.Stat(sessionPath)
	if err != nil {
		t.Fatalf("stat sessions file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("sessions file permissions = %o, want 600", info.Mode().Perm())
	}

	restarted, _ := openAuthServer(t, dir)
	rec := authRequest(restarted, http.MethodGet, "/api/bootstrap", "", cookie.Value)
	if rec.Code != http.StatusOK {
		t.Fatalf("bootstrap after restart status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
}

func TestLogoutRevokesPersistedSession(t *testing.T) {
	s, _, dir := testAuthServer(t)
	token := authLogin(t, s, "admin123").Value
	if rec := authRequest(s, http.MethodPost, "/api/logout", "", token); rec.Code != http.StatusOK {
		t.Fatalf("logout status = %d; body = %s", rec.Code, rec.Body.String())
	}

	restarted, _ := openAuthServer(t, dir)
	if rec := authRequest(restarted, http.MethodGet, "/api/bootstrap", "", token); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bootstrap after logout and restart status = %d, want 401", rec.Code)
	}
}

func TestExpiredPersistedSessionIsRejectedAfterRestart(t *testing.T) {
	s, _, dir := testAuthServer(t)
	token := authLogin(t, s, "admin123").Value
	s.mu.Lock()
	s.sessions[sessionTokenKey(token)] = time.Now().Add(-time.Minute)
	if err := s.saveSessionsLocked(); err != nil {
		s.mu.Unlock()
		t.Fatalf("persist expired session: %v", err)
	}
	s.mu.Unlock()

	restarted, _ := openAuthServer(t, dir)
	if rec := authRequest(restarted, http.MethodGet, "/api/bootstrap", "", token); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bootstrap with expired session status = %d, want 401", rec.Code)
	}
}
