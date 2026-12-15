package server

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

func (s *Server) cloudHostTimeout() time.Duration {
	if s.cfg.CloudHostTimeout > 0 {
		return s.cfg.CloudHostTimeout
	}
	return 10 * time.Minute
}

// CheckCloudHosts marks cloud hosts that have not enrolled within the timeout
// with a troubleshooting message and audits the failure.
func (s *Server) CheckCloudHosts(ctx context.Context, now time.Time) (int, error) {
	agents, err := s.store.UnenrolledCloudAgents(ctx, now.Add(-s.cloudHostTimeout()))
	if err != nil {
		return 0, err
	}
	marked := 0
	for _, agent := range agents {
		if agent.CloudAccountID == nil || agent.InstanceName == "" {
			continue
		}
		message := ""
		account, ciphertext, err := s.store.CloudAccountCredentials(ctx, agent.UserID, *agent.CloudAccountID)
		if err != nil {
			message = "cloud account is unavailable; check the instance in the cloud console"
		} else if credentials, openErr := s.box.Open(ciphertext); openErr != nil {
			message = "cloud credentials could not be read; check the instance in the cloud console"
		} else if status, statusErr := s.gcp.GetInstanceStatus(ctx, credentials, account.Project, account.Zone, agent.InstanceName); statusErr != nil {
			slog.Warn("cloud instance status failed", "error", statusErr, "agent", agent.ID)
			message = "could not read the instance status; check the service account permissions"
		} else if status != "RUNNING" {
			message = fmt.Sprintf("instance is %s; check the image and the startup script", strings.ToLower(status))
		} else {
			message = "instance is running but the agent has not enrolled; check the startup script, /opt/actions-runner and LABIC_AGENT_DIST_DIR"
		}
		if err := s.store.SetAgentProvisionError(ctx, agent.ID, message); err != nil {
			slog.Warn("record cloud host health failed", "error", err, "agent", agent.ID)
			continue
		}
		marked++
		if err := s.store.AddAudit(ctx, agent.UserID, "cloud_host_unhealthy", fmt.Sprintf("agent:%d", agent.ID)); err != nil {
			slog.Warn("audit cloud host health failed", "error", err)
		}
	}
	return marked, nil
}
