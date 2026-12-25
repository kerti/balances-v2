package httpserver

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"os"

	"github.com/kerti/balances-v2/backend/internal/version"
)

type healthzResponse struct {
	OK        bool   `json:"ok"`
	Version   string `json:"version"`
	DeployEnv string `json:"deploy_env"`
}

// handleHealthz runs no SQL (ADR-0060 R4). The database has one connection that a
// long write holds, so a query here would report a busy server as a dead one and
// turn the container unhealthy for doing its job. What it can honestly say is
// whether the path still names the file this process opened: SQLite keeps writing
// to the inode it opened even after the path is deleted or replaced, so a swapped
// or removed database is the failure a probe can catch.
func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	if !s.dbFile.Same() {
		slog.Error("healthz: the database path no longer names the file this process opened")
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	// BALANCES_DEPLOY_ENV is read per-request (not baked at build time, unlike
	// version.Version): it varies per deploy target for one build-once image
	// (#354), so it's set as a runtime env var (fly.toml --env / compose
	// environment) rather than a Docker build-arg.
	deployEnv := os.Getenv("BALANCES_DEPLOY_ENV")
	if deployEnv == "" {
		deployEnv = "local"
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(healthzResponse{OK: true, Version: version.Version, DeployEnv: deployEnv})
}
