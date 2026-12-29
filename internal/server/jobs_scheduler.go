package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

type capacityRequestPayload struct {
	Repository    string   `json:"repository"`
	RepositoryURL string   `json:"repository_url"`
	Labels        []string `json:"labels"`
	Desired       int      `json:"desired"`
}

type capacityAckPayload struct {
	Repository string   `json:"repository"`
	Labels     []string `json:"labels"`
	Count      int      `json:"count"`
	Reason     string   `json:"reason,omitempty"`
}

type poolDemand struct {
	Repository string
	Labels     []string
	Count      int
}

type capacityChange struct {
	agent   store.Agent
	payload capacityRequestPayload
	key     string
}

type poolView struct {
	Repository string
	Labels     string
	Pending    int
	Desired    int
	Actual     int
	Agents     string
}

func poolKey(repository string, labels []string) string {
	return repository + "|" + strings.Join(labels, ",")
}

// scheduleUserJobs reconciles the desired runner count with the pending job
// queue. The platform does not choose which job a runner runs; it only provides
// enough matching capacity for the queue.
func (s *Server) scheduleUserJobs(userID int64) {
	// A pass decides from the queue and the balance that it read. Another pass in
	// between would be undone with older numbers.
	s.scheduleMu.Lock()
	defer s.scheduleMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	pending, err := s.store.PendingJobs(ctx, userID)
	if err != nil {
		slog.Warn("load pending jobs failed", "error", err)
		return
	}
	owned, err := s.store.AgentsByUser(ctx, userID)
	if err != nil {
		slog.Warn("load agents for dispatch failed", "error", err)
		return
	}
	platform, err := s.store.PlatformAgents(ctx)
	if err != nil {
		slog.Warn("load platform agents failed", "error", err)
	}
	balance, err := s.store.Balance(ctx, userID)
	if err != nil {
		slog.Warn("load balance for dispatch failed", "error", err)
	}
	reserved, err := s.store.ReservedPlatformCredits(ctx, userID, s.cfg.RateForOS)
	if err != nil {
		slog.Warn("load reserved credits for dispatch failed", "error", err)
		reserved = balance
	}
	available := balance - reserved
	agents := make([]store.Agent, 0, len(owned)+len(platform))
	seen := map[int64]bool{}
	for _, agent := range owned {
		agents = append(agents, agent)
		seen[agent.ID] = true
	}
	for _, agent := range platform {
		if seen[agent.ID] {
			continue
		}
		agents = append(agents, agent)
	}
	online := s.agents.onlineIDs()
	now := s.now()

	demand := map[string]*poolDemand{}
	for _, job := range pending {
		if job.RunnerClass != "" {
			// On-demand machines run it.
			continue
		}
		labels := splitLabels(job.Labels)
		key := poolKey(job.RepositoryFullName, labels)
		pool := demand[key]
		if pool == nil {
			pool = &poolDemand{Repository: job.RepositoryFullName, Labels: labels}
			demand[key] = pool
		}
		pool.Count++
	}

	targetGroups := map[string]int64{}
	for key, pool := range demand {
		groupID, err := s.store.PoolGroupFor(ctx, userID, pool.Repository, canonicalLabels(pool.Labels))
		if err == nil && groupID > 0 {
			targetGroups[key] = groupID
		}
	}
	agentsByID := map[int64]store.Agent{}
	agentList := make([]store.Agent, 0, len(agents))
	for _, agent := range agents {
		if !online[agent.ID] {
			continue
		}
		if agent.Source == "platform" && available < s.agentRate(agent) {
			continue
		}
		agentsByID[agent.ID] = agent
		agentList = append(agentList, agent)
	}
	// Free user-owned hosts are preferred over shared platform hosts.
	sort.SliceStable(agentList, func(i, j int) bool {
		pi := agentList[i].Source == "platform"
		pj := agentList[j].Source == "platform"
		if pi != pj {
			return !pi
		}
		return agentList[i].ID < agentList[j].ID
	})

	changes := []capacityChange{}
	s.jobMu.Lock()
	if s.allocations == nil {
		s.allocations = map[int64]map[string]int{}
	}
	// Platform slots already allocated in earlier passes also hold credits, so
	// rescheduling cannot spend the same balance again. Releases add them back.
	creditAvailable := available
	for agentID, byPool := range s.allocations {
		agent, ok := agentsByID[agentID]
		if !ok || agent.Source != "platform" {
			continue
		}
		for _, count := range byPool {
			if count > 0 {
				creditAvailable -= int64(count) * s.agentRate(agent)
			}
		}
	}
	// Drop allocations for offline agents and pools that no longer have work.
	for agentID, byPool := range s.allocations {
		agent, ok := agentsByID[agentID]
		if !ok {
			delete(s.allocations, agentID)
			continue
		}
		for key, count := range byPool {
			if _, ok := demand[key]; ok {
				continue
			}
			repository, labelsText, _ := strings.Cut(key, "|")
			if count != 0 {
				if agent.Source == "platform" {
					creditAvailable += int64(count) * s.agentRate(agent)
				}
				changes = append(changes, capacityChange{
					agent: agent,
					payload: capacityRequestPayload{
						Repository: repository, RepositoryURL: "https://github.com/" + repository,
						Labels: splitLabels(labelsText), Desired: 0,
					},
					key: key,
				})
			}
			byPool[key] = 0
		}
	}

	for key, pool := range demand {
		current := 0
		for agentID, byPool := range s.allocations {
			if _, ok := agentsByID[agentID]; ok {
				current += byPool[key]
			}
		}
		// Release capacity held by agents that no longer match the labels.
		for agentID, byPool := range s.allocations {
			count := byPool[key]
			if count == 0 {
				continue
			}
			agent, ok := agentsByID[agentID]
			if !ok || agentServesPool(agent, pool.Labels, targetGroups[key]) {
				continue
			}
			if agent.Source == "platform" {
				creditAvailable += int64(count) * s.agentRate(agent)
			}
			byPool[key] = 0
			current -= count
			changes = append(changes, capacityChange{
				agent: agent,
				payload: capacityRequestPayload{
					Repository: pool.Repository, RepositoryURL: "https://github.com/" + pool.Repository,
					Labels: pool.Labels, Desired: 0,
				},
				key: key,
			})
		}
		if current > pool.Count {
			// Reduce excess, preferring agents that no longer serve the labels.
			for agentID, byPool := range s.allocations {
				count := byPool[key]
				if count == 0 {
					continue
				}
				agent := agentsByID[agentID]
				excess := current - pool.Count
				if excess <= 0 {
					break
				}
				remove := count
				if remove > excess {
					remove = excess
				}
				if !agentServesPool(agent, pool.Labels, targetGroups[key]) {
					remove = count
				}
				target := count - remove
				byPool[key] = target
				current -= remove
				if agent.Source == "platform" {
					creditAvailable += int64(remove) * s.agentRate(agent)
				}
				changes = append(changes, capacityChange{
					agent: agent,
					payload: capacityRequestPayload{
						Repository: pool.Repository, RepositoryURL: "https://github.com/" + pool.Repository,
						Labels: pool.Labels, Desired: target,
					},
					key: key,
				})
			}
			continue
		}
		if current >= pool.Count {
			continue
		}
		want := pool.Count
		for _, agent := range agentList {
			if want <= 0 {
				break
			}
			if !agentServesPool(agent, pool.Labels, targetGroups[key]) {
				continue
			}
			if until, ok := s.capacityDeclined[agent.ID][key]; ok && until.After(now) {
				continue
			}
			used := 0
			for _, count := range s.allocations[agent.ID] {
				used += count
			}
			maxJobs := agent.MaxJobs
			if maxJobs <= 0 {
				maxJobs = 1
			}
			free := maxJobs - used
			if free <= 0 {
				continue
			}
			add := free
			if add > want-current {
				add = want - current
			}
			if add <= 0 {
				continue
			}
			rate := int64(0)
			if agent.Source == "platform" {
				rate = s.agentRate(agent)
				if creditAvailable < rate {
					continue
				}
				if slots := creditAvailable / rate; int64(add) > slots {
					add = int(slots)
				}
				if add <= 0 {
					continue
				}
			}
			if s.allocations[agent.ID] == nil {
				s.allocations[agent.ID] = map[string]int{}
			}
			target := s.allocations[agent.ID][key] + add
			s.allocations[agent.ID][key] = target
			current += add
			if rate > 0 {
				creditAvailable -= int64(add) * rate
			}
			changes = append(changes, capacityChange{
				agent: agent,
				payload: capacityRequestPayload{
					Repository: pool.Repository, RepositoryURL: "https://github.com/" + pool.Repository,
					Labels: pool.Labels, Desired: target,
				},
				key: key,
			})
		}
	}
	s.jobMu.Unlock()

	for _, change := range changes {
		if !s.sendCapacityRequest(change.agent, change.payload) {
			s.setAllocation(change.agent.ID, change.key, 0)
			go s.scheduleUserJobs(userID)
		}
	}
}

// poolViews summarizes the pending queue and the allocated runners.
func (s *Server) poolViews(jobs []store.Job, agents []store.Agent, machines []store.Machine) []poolView {
	pending := map[string]int{}
	repository := map[string]string{}
	labels := map[string]string{}
	for _, job := range jobs {
		if job.State != store.JobPending {
			continue
		}
		if job.RunnerClass != "" {
			job.Labels = job.RunnerClass
		}
		key := poolKey(job.RepositoryFullName, splitLabels(job.Labels))
		pending[key]++
		repository[key] = job.RepositoryFullName
		labels[key] = job.Labels
	}
	names := map[int64]string{}
	for _, agent := range agents {
		names[agent.ID] = agent.Name
	}
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	actual := map[string]int{}
	agentsFor := map[string][]string{}
	for agentID, byPool := range s.allocations {
		for key, count := range byPool {
			if count <= 0 {
				continue
			}
			actual[key] += count
			if name, ok := names[agentID]; ok {
				agentsFor[key] = append(agentsFor[key], name)
			}
		}
	}
	for _, machine := range machines {
		if machine.State == store.MachineCreating || machine.State == store.MachineWaiting {
			key := poolKey(machine.RepositoryFullName, []string{machine.Class})
			actual[key]++
			agentsFor[key] = []string{"on-demand"}
		}
	}
	keys := map[string]bool{}
	for key := range pending {
		keys[key] = true
	}
	for key := range actual {
		keys[key] = true
	}
	out := make([]poolView, 0, len(keys))
	for key := range keys {
		pool := poolView{
			Repository: repository[key], Labels: labels[key],
			Pending: pending[key], Desired: pending[key], Actual: actual[key],
		}
		if pool.Repository == "" {
			pool.Repository, pool.Labels, _ = strings.Cut(key, "|")
		}
		sort.Strings(agentsFor[key])
		pool.Agents = strings.Join(agentsFor[key], ", ")
		out = append(out, pool)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repository == out[j].Repository {
			return out[i].Labels < out[j].Labels
		}
		return out[i].Repository < out[j].Repository
	})
	return out
}

func (s *Server) sendCapacityRequest(agent store.Agent, payload capacityRequestPayload) bool {
	raw, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	body, err := json.Marshal(agentEnvelope{
		Version: 1,
		Type:    "capacity.request",
		Payload: raw,
	})
	if err != nil {
		return false
	}
	return s.agents.enqueue(agent.ID, body)
}

func (s *Server) handleCapacityAccepted(agentID, userID int64, ack capacityAckPayload) {
	labels := normalizeDispatchLabels(ack.Labels)
	if ack.Repository == "" || ack.Count < 0 {
		return
	}
	s.jobMu.Lock()
	if s.capacityDeclined[agentID] != nil {
		delete(s.capacityDeclined[agentID], poolKey(ack.Repository, labels))
	}
	s.jobMu.Unlock()
	maxJobs := 1
	if agent, err := s.store.AgentByID(context.Background(), userID, agentID); err == nil && agent.MaxJobs > 0 {
		maxJobs = agent.MaxJobs
	}
	if ack.Count > maxJobs {
		ack.Count = maxJobs
	}
	key := poolKey(ack.Repository, labels)
	s.setAllocation(agentID, key, ack.Count)
	go s.scheduleUserJobs(s.poolTenant(ack.Repository, userID))
}

// poolTenant resolves the repository owner so capacity replies from shared
// platform agents reschedule the tenant that owns the pool.
func (s *Server) poolTenant(repository string, fallback int64) int64 {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, owner, _, err := s.store.RepositoryDispatch(ctx, repository)
	if err != nil || owner <= 0 {
		return fallback
	}
	return owner
}

func (s *Server) allocationFor(agentID int64, key string) bool {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	return s.allocations[agentID][key] > 0
}

func (s *Server) scheduleForAgent(agent store.Agent) {
	if agent.Source == "platform" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ids, err := s.store.PendingJobUserIDs(ctx)
		if err != nil {
			slog.Warn("load pending job owners failed", "error", err)
			return
		}
		for _, id := range ids {
			s.scheduleUserJobs(id)
		}
		return
	}
	s.scheduleUserJobs(agent.UserID)
}

func (s *Server) handleCapacityRejected(agentID, userID int64, ack capacityAckPayload) {
	labels := normalizeDispatchLabels(ack.Labels)
	if ack.Repository == "" {
		return
	}
	key := poolKey(ack.Repository, labels)
	s.setAllocation(agentID, key, 0)
	s.jobMu.Lock()
	if s.capacityDeclined[agentID] == nil {
		s.capacityDeclined[agentID] = map[string]time.Time{}
	}
	s.capacityDeclined[agentID][key] = s.now().Add(s.capacityRetry)
	s.jobMu.Unlock()
	tenant := s.poolTenant(ack.Repository, userID)
	go s.scheduleUserJobs(tenant)
	if s.capacityRetry > 0 {
		time.AfterFunc(s.capacityRetry, func() { s.scheduleUserJobs(tenant) })
	}
}

func (s *Server) decrementAllocation(agentID int64, key string) {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	if s.allocations == nil || s.allocations[agentID] == nil {
		return
	}
	if s.allocations[agentID][key] > 0 {
		s.allocations[agentID][key]--
	}
}

func (s *Server) setAllocation(agentID int64, key string, count int) {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	if s.allocations == nil {
		s.allocations = map[int64]map[string]int{}
	}
	if s.allocations[agentID] == nil {
		s.allocations[agentID] = map[string]int{}
	}
	s.allocations[agentID][key] = count
}

// clearAgentAllocations removes pool targets when an agent disconnects.
func (s *Server) clearAgentAllocations(agentID int64) {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	if s.allocations == nil {
		return
	}
	delete(s.allocations, agentID)
}

// agentServesPool reports whether the agent matches the pool labels and, when
// the pool targets a group, belongs to that group.
func agentServesPool(agent store.Agent, labels []string, groupID int64) bool {
	if !labelsMatchAgent(labels, agent) {
		return false
	}
	if groupID <= 0 {
		return true
	}
	return agent.GroupID != nil && *agent.GroupID == groupID
}

// canonicalLabels returns a stable comma separated label key for pool targets.
func canonicalLabels(labels []string) string {
	sorted := append([]string(nil), labels...)
	sort.Strings(sorted)
	return strings.Join(sorted, ",")
}

func labelsMatchAgent(labels []string, agent store.Agent) bool {
	if !hasLabel(labels, "self-hosted") {
		return false
	}
	available := map[string]bool{"self-hosted": true}
	for _, label := range splitLabels(agent.Labels) {
		available[label] = true
	}
	osLabel := labelValue(agent.OS)
	available[osLabel] = true
	if osLabel == "darwin" || osLabel == "macos" {
		available["darwin"] = true
		available["macos"] = true
	}
	available[store.NormalizeArch(agent.Arch)] = true
	for _, label := range labels {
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
