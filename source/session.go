package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"time"
)

const (
	sessionTTL         = 30 * 24 * time.Hour
	sessionFileVersion = 1
)

type sessionFileData struct {
	Version  int                  `json:"version"`
	Sessions map[string]time.Time `json:"sessions"`
}

func sessionTokenKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *Server) initSessionPersistence(dir string) {
	if dir == "" {
		return
	}
	s.sessionFile = filepath.Join(dir, "sessions.json")
	s.loadSessions()
}

func (s *Server) loadSessions() {
	if s.sessionFile == "" {
		return
	}
	b, err := os.ReadFile(s.sessionFile)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		log.Printf("[auth] 读取登录会话失败: %v", err)
		return
	}
	var data sessionFileData
	if err := json.Unmarshal(b, &data); err != nil {
		log.Printf("[auth] 解析登录会话失败: %v", err)
		return
	}
	now := time.Now()
	for key, exp := range data.Sessions {
		if exp.After(now) {
			s.sessions[key] = exp
		}
	}
}

func (s *Server) saveSessionsLocked() error {
	if s.sessionFile == "" {
		return nil
	}
	now := time.Now()
	for key, exp := range s.sessions {
		if !exp.After(now) {
			delete(s.sessions, key)
		}
	}
	b, err := json.MarshalIndent(sessionFileData{
		Version:  sessionFileVersion,
		Sessions: s.sessions,
	}, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.sessionFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.sessionFile)
}
