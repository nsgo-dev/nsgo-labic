package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
)

// agentDistFile maps a published target to the binary name inside its directory.
var agentDistFile = map[string]string{
	"linux-amd64":   "labic-agent",
	"linux-arm64":   "labic-agent",
	"darwin-amd64":  "labic-agent",
	"darwin-arm64":  "labic-agent",
	"windows-amd64": "labic-agent.exe",
	"windows-arm64": "labic-agent.exe",
}

func (s *Server) handleInstallSh(w http.ResponseWriter, r *http.Request) {
	s.serveInstallScript(w, "install.sh", "text/x-shellscript; charset=utf-8")
}

func (s *Server) handleInstallPs1(w http.ResponseWriter, r *http.Request) {
	s.serveInstallScript(w, "install.ps1", "text/plain; charset=utf-8")
}

func (s *Server) serveInstallScript(w http.ResponseWriter, name, contentType string) {
	body, err := assets.ReadFile("scripts/" + name)
	if err != nil {
		http.Error(w, "install script is not available", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Write(body)
}

// agentArtifactPath resolves a published target to a file under the configured
// distribution directory. Only allowlisted targets reach the filesystem.
func (s *Server) agentArtifactPath(target string) (string, string, bool) {
	name, ok := agentDistFile[target]
	if !ok || s.cfg.AgentDistDir == "" {
		return "", "", false
	}
	return filepath.Join(s.cfg.AgentDistDir, target, name), name, true
}

func (s *Server) handleAgentBinary(w http.ResponseWriter, r *http.Request) {
	path, name, ok := s.agentArtifactPath(r.PathValue("target"))
	if !ok {
		http.Error(w, "agent binary is not published by this deployment", http.StatusNotFound)
		return
	}
	file, err := os.Open(path)
	if err != nil {
		slog.Warn("agent artifact missing", "target", r.PathValue("target"), "error", err)
		http.Error(w, "agent binary is not published by this deployment", http.StatusNotFound)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.IsDir() {
		http.Error(w, "agent binary is not published by this deployment", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, name, info.ModTime(), file)
}

func (s *Server) handleAgentSha256(w http.ResponseWriter, r *http.Request) {
	path, name, ok := s.agentArtifactPath(r.PathValue("target"))
	if !ok {
		http.Error(w, "agent binary is not published by this deployment", http.StatusNotFound)
		return
	}
	file, err := os.Open(path)
	if err != nil {
		http.Error(w, "agent binary is not published by this deployment", http.StatusNotFound)
		return
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		slog.Error("hash agent artifact failed", "error", err)
		http.Error(w, "could not read the agent binary", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(sum.Sum(nil)), name)
}
