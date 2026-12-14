package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	jobOfferTimeout  = 10 * time.Second
	jobRetryDelay    = 30 * time.Second
	jobAcceptTimeout = 15 * time.Minute
)

// jobOffer is an outstanding offer held in memory. The job stays pending in
// the store until an agent accepts it.
type jobOffer struct {
	jobID   int64
	agentID int64
	userID  int64
}

type jobOfferPayload struct {
	JobID         int64    `json:"job_id"`
	GitHubJobID   int64    `json:"github_job_id"`
	RunID         int64    `json:"run_id"`
	Repository    string   `json:"repository"`
	RepositoryURL string   `json:"repository_url"`
	WorkflowName  string   `json:"workflow_name"`
	JobName       string   `json:"job_name"`
	Labels        []string `json:"labels"`
}

// scheduleUserJobs matches pending jobs to online agents and sends offers.
// A job is offered to one agent at a time; the job remains pending until an
// agent accepts it.
func (s *Server) scheduleUserJobs(userID int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	pending, err := s.store.PendingJobs(ctx, userID)
	if err != nil {
		slog.Warn("load pending jobs failed", "error", err)
		return
	}
	if len(pending) == 0 {
		return
	}
	agents, err := s.store.AgentsByUser(ctx, userID)
	if err != nil {
		slog.Warn("load agents for dispatch failed", "error", err)
		return
	}
	online := s.agents.onlineIDs()
	now := s.now()

	type match struct {
		job   store.Job
		agent store.Agent
	}
	offers := []match{}

	s.jobMu.Lock()
	for jobID, declinedBy := range s.declined {
		for agentID, until := range declinedBy {
			if !until.After(now) {
				delete(declinedBy, agentID)
			}
		}
		if len(declinedBy) == 0 {
			delete(s.declined, jobID)
		}
	}
	for _, job := range pending {
		if _, offered := s.jobOffers[job.ID]; offered {
			continue
		}
		for _, agent := range agents {
			if !online[agent.ID] {
				continue
			}
			if until, ok := s.declined[job.ID][agent.ID]; ok && until.After(now) {
				continue
			}
			maxJobs := agent.MaxJobs
			if maxJobs <= 0 {
				maxJobs = 1
			}
			active, err := s.store.AgentActiveJobs(ctx, agent.ID)
			if err != nil {
				continue
			}
			if active+len(s.offers[agent.ID]) >= maxJobs {
				continue
			}
			if !jobMatchesAgent(job, agent) {
				continue
			}
			if s.offers[agent.ID] == nil {
				s.offers[agent.ID] = map[int64]*jobOffer{}
			}
			s.offers[agent.ID][job.ID] = &jobOffer{jobID: job.ID, agentID: agent.ID, userID: userID}
			s.jobOffers[job.ID] = agent.ID
			offers = append(offers, match{job: job, agent: agent})
			break
		}
	}
	s.jobMu.Unlock()

	for _, merge := range offers {
		if !s.sendJobOffer(merge.job, merge.agent) {
			s.dropOffer(merge.agent.ID, merge.job.ID)
			s.markDeclined(merge.job.ID, merge.agent.ID)
			go s.scheduleUserJobs(userID)
			continue
		}
		go s.expireJobOffer(merge.agent.ID, merge.job.ID)
	}
}

func (s *Server) sendJobOffer(job store.Job, agent store.Agent) bool {
	payload, err := json.Marshal(jobOfferPayload{
		JobID:         job.ID,
		GitHubJobID:   job.GitHubJobID,
		RunID:         job.RunID,
		Repository:    job.RepositoryFullName,
		RepositoryURL: "https://github.com/" + job.RepositoryFullName,
		WorkflowName:  job.WorkflowName,
		JobName:       job.JobName,
		Labels:        splitLabels(job.Labels),
	})
	if err != nil {
		slog.Error("encode job offer failed", "error", err)
		return false
	}
	body, err := json.Marshal(agentEnvelope{
		Version: 1,
		Type:    "job.offer",
		ID:      fmt.Sprintf("job:%d", job.ID),
		Payload: payload,
	})
	if err != nil {
		return false
	}
	return s.agents.enqueue(agent.ID, body)
}

func (s *Server) expireJobOffer(agentID, jobID int64) {
	time.Sleep(s.offerTimeout)
	s.jobMu.Lock()
	agentOffers := s.offers[agentID]
	offer := agentOffers[jobID]
	if offer == nil {
		s.jobMu.Unlock()
		return
	}
	delete(agentOffers, jobID)
	if len(agentOffers) == 0 {
		delete(s.offers, agentID)
	}
	delete(s.jobOffers, jobID)
	s.jobMu.Unlock()
	s.sendJobWithdrawn(agentID, jobID, "offer expired")
	s.markDeclined(jobID, agentID)
	slog.Debug("job offer expired", "job", jobID, "agent", agentID)
	go s.scheduleUserJobs(offer.userID)
	s.retryLater(offer.userID)
}

func (s *Server) sendJobWithdrawn(agentID, jobID int64, reason string) {
	payload, _ := json.Marshal(map[string]any{"job_id": jobID, "reason": reason})
	body, _ := json.Marshal(agentEnvelope{
		Version: 1,
		Type:    "job.withdrawn",
		ID:      fmt.Sprintf("job:%d", jobID),
		Payload: payload,
	})
	s.agents.enqueue(agentID, body)
}

func (s *Server) acceptJobOffer(agentID, jobID int64) bool {
	s.jobMu.Lock()
	agentOffers := s.offers[agentID]
	offer := agentOffers[jobID]
	if offer == nil {
		s.jobMu.Unlock()
		return false
	}
	delete(agentOffers, jobID)
	if len(agentOffers) == 0 {
		delete(s.offers, agentID)
	}
	delete(s.jobOffers, jobID)
	s.jobMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	job, ok, err := s.store.AcceptJob(ctx, jobID, agentID, s.now())
	if err != nil {
		slog.Error("accept job failed", "error", err)
		go s.scheduleUserJobs(offer.userID)
		return false
	}
	if !ok {
		go s.scheduleUserJobs(offer.userID)
		return false
	}
	if err := s.store.AddAudit(ctx, job.UserID, "job_accepted", fmtJobSubject(job.ID)); err != nil {
		slog.Warn("audit accepted job failed", "error", err)
	}
	if _, err := s.store.AddJobLedger(ctx, store.JobLedgerEntry{
		JobID:      job.ID,
		AgentID:    agentID,
		Event:      "accepted",
		EventKey:   fmt.Sprintf("%d:accepted", job.ID),
		OccurredAt: s.now(),
	}); err != nil {
		slog.Warn("record accepted ledger failed", "error", err)
	}
	if s.acceptTimeout > 0 {
		time.AfterFunc(s.acceptTimeout, func() { s.releaseStaleAccepted(job.ID, job.UserID) })
	}
	return true
}

// releaseStaleAccepted returns an accepted job to pending when the agent never
// reports that it prepared or started the runner. The delay keeps a slow but
// healthy agent from being preempted.
func (s *Server) releaseStaleAccepted(jobID, userID int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	job, err := s.store.JobByID(ctx, userID, jobID)
	if err != nil || job.State != store.JobAccepted {
		return
	}
	ledger, err := s.store.JobLedger(ctx, jobID)
	if err != nil {
		return
	}
	for _, entry := range ledger {
		switch entry.Event {
		case "prepared", "started", "finished", "failed":
			return
		}
	}
	released, err := s.store.ReleaseJobIfAccepted(ctx, jobID, s.now())
	if err != nil {
		slog.Warn("release stale accepted job failed", "job", jobID, "error", err)
		return
	}
	if !released {
		return
	}
	if err := s.store.AddAudit(ctx, userID, "job_released", fmtJobSubject(jobID)); err != nil {
		slog.Warn("audit released job failed", "error", err)
	}
	go s.scheduleUserJobs(userID)
}

func (s *Server) rejectJobOffer(agentID, jobID int64, reason string, userID int64) {
	s.dropOffer(agentID, jobID)
	s.markDeclined(jobID, agentID)
	slog.Debug("agent rejected job offer", "agent", agentID, "job", jobID, "reason", reason)
	go s.scheduleUserJobs(userID)
	s.retryLater(userID)
}

func (s *Server) retryLater(userID int64) {
	if s.retryDelay <= 0 {
		return
	}
	time.AfterFunc(s.retryDelay, func() { s.scheduleUserJobs(userID) })
}

func (s *Server) dropOffer(agentID, jobID int64) {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	agentOffers := s.offers[agentID]
	if _, ok := agentOffers[jobID]; !ok {
		return
	}
	delete(agentOffers, jobID)
	if len(agentOffers) == 0 {
		delete(s.offers, agentID)
	}
	delete(s.jobOffers, jobID)
}

func (s *Server) markDeclined(jobID, agentID int64) {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	if s.declined[jobID] == nil {
		s.declined[jobID] = map[int64]time.Time{}
	}
	s.declined[jobID][agentID] = s.now().Add(s.retryDelay)
}

// clearAgentOffers removes pending offers when an agent disconnects.
func (s *Server) clearAgentOffers(agentID int64) (userID int64) {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	offers := s.offers[agentID]
	if len(offers) == 0 {
		return 0
	}
	for jobID, offer := range offers {
		delete(s.jobOffers, jobID)
		userID = offer.userID
	}
	delete(s.offers, agentID)
	return userID
}

func jobMatchesAgent(job store.Job, agent store.Agent) bool {
	jobLabels := splitLabels(job.Labels)
	if !hasLabel(jobLabels, "self-hosted") {
		return false
	}
	available := map[string]bool{"self-hosted": true}
	for _, label := range splitLabels(agent.Labels) {
		available[label] = true
	}
	available[labelValue(agent.OS)] = true
	available[store.NormalizeArch(agent.Arch)] = true
	for _, label := range jobLabels {
		if !available[label] {
			return false
		}
	}
	return true
}

func splitLabels(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}
