package server

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func TestAgentServesPoolGroup(t *testing.T) {
	groupID := int64(7)
	agent := store.Agent{Labels: "labic-linux-x64", OS: "linux", Arch: "amd64", GroupID: &groupID}
	if !agentServesPool(agent, []string{"self-hosted", "linux", "labic-linux-x64"}, groupID) {
		t.Fatal("group agent rejected its own group")
	}
	if agentServesPool(agent, []string{"self-hosted", "linux", "labic-linux-x64"}, groupID+1) {
		t.Fatal("group agent accepted for another group")
	}
	if !agentServesPool(agent, []string{"self-hosted", "linux", "labic-linux-x64"}, 0) {
		t.Fatal("untargeted pool rejected a matching agent")
	}
	platform := store.Agent{Labels: "labic-linux-x64", OS: "linux", Arch: "amd64", Source: "platform"}
	if agentServesPool(platform, []string{"self-hosted", "linux", "labic-linux-x64"}, groupID) {
		t.Fatal("platform agent accepted a group-targeted pool")
	}
	if !agentServesPool(platform, []string{"self-hosted", "linux", "labic-linux-x64"}, 0) {
		t.Fatal("platform agent rejected an untargeted pool")
	}
}

func TestPoolGroupHandlers(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	csrf := h.cookie(t, csrfCookie)
	resp, _ := h.postFormBody(t, "/agent-groups", url.Values{"csrf": {csrf}, "name": {"builders"}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("create group = %d", resp.StatusCode)
	}
	groups, _ := h.store.AgentGroupsByUser(ctx, 1)
	if len(groups) != 1 {
		t.Fatalf("groups = %+v", groups)
	}
	groupID := strconv.FormatInt(groups[0].ID, 10)
	resp, _ = h.postFormBody(t, "/agent-groups/targets", url.Values{
		"csrf": {csrf}, "repository": {"acme/one"}, "labels": {"self-hosted,linux,self-hosted"}, "group_id": {groupID},
	})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("target pool = %d", resp.StatusCode)
	}
	targets, err := h.store.PoolGroupsByUser(ctx, 1)
	if err != nil || len(targets) != 1 || targets[0].Labels != "linux,self-hosted" || targets[0].GroupName != "builders" {
		t.Fatalf("targets = %+v err = %v", targets, err)
	}
	_, body := h.get(t, "/groups")
	if !strings.Contains(readable(body), "acme/one linux,self-hosted builders") || !strings.Contains(body, "Use only this group") {
		t.Fatal("the page for groups does not show the pool target or form")
	}
	for _, form := range []url.Values{
		{"csrf": {csrf}, "repository": {"acme/missing"}, "labels": {"linux"}, "group_id": {groupID}},
		{"csrf": {csrf}, "repository": {"acme/one"}, "labels": {""}, "group_id": {groupID}},
		{"csrf": {csrf}, "repository": {"acme/one"}, "labels": {"linux"}, "group_id": {"9999"}},
	} {
		if resp, _ := h.postFormBody(t, "/agent-groups/targets", form); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("bad target %v = %d", form, resp.StatusCode)
		}
	}
	if resp, _ := h.postFormBody(t, "/agent-groups/targets", url.Values{
		"csrf": {"forged"}, "repository": {"acme/one"}, "labels": {"linux"}, "group_id": {groupID},
	}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad csrf = %d", resp.StatusCode)
	}
	resp, _ = h.postFormBody(t, "/agent-groups/targets/"+strconv.FormatInt(targets[0].ID, 10)+"/delete",
		url.Values{"csrf": {csrf}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("delete target = %d", resp.StatusCode)
	}
	if targets, _ := h.store.PoolGroupsByUser(ctx, 1); len(targets) != 0 {
		t.Fatalf("target not deleted: %+v", targets)
	}
	resp, _ = h.postFormBody(t, "/agent-groups/targets/"+strconv.FormatInt(targets0ID(t), 10)+"/delete",
		url.Values{"csrf": {csrf}})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("delete missing = %d", resp.StatusCode)
	}
	events, _ := h.store.AuditByUser(ctx, 1, 30)
	actions := map[string]bool{}
	for _, event := range events {
		actions[event.Action] = true
	}
	if !actions["pool_group_set"] || !actions["pool_group_deleted"] {
		t.Fatalf("audit actions = %+v", actions)
	}
}

func targets0ID(t *testing.T) int64 { return 99999 }

func TestGroupTargetedCapacityOnlyReachesGroupAgents(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	g1, err := h.store.CreateAgentGroup(ctx, 1, "builders")
	if err != nil {
		t.Fatal(err)
	}
	g2, err := h.store.CreateAgentGroup(ctx, 1, "deployers")
	if err != nil {
		t.Fatal(err)
	}
	a1 := h.enrollPoolAgent(t, []string{"labic-linux-x64"}, 1)
	a2 := h.enrollPoolAgent(t, []string{"labic-linux-x64"}, 1)
	if _, err := h.store.AssignAgentGroup(ctx, 1, a1.AgentID, &g1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.AssignAgentGroup(ctx, 1, a2.AgentID, &g2.ID); err != nil {
		t.Fatal(err)
	}
	conn1, _, err := h.dialAgent(t, a1.AgentToken)
	if err != nil {
		t.Fatal(err)
	}
	defer conn1.CloseNow()
	conn2, _, err := h.dialAgent(t, a2.AgentToken)
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.CloseNow()
	for _, conn := range []*websocket.Conn{conn1, conn2} {
		sendAgentMessage(t, conn, "ping", map[string]any{})
		readAgentMessageType(t, conn, "pong")
	}

	jobLabels := []string{"self-hosted", "linux", "labic-linux-x64"}
	labelsKey := canonicalLabels(jobLabels)
	if _, err := h.store.SetPoolGroup(ctx, 1, "acme/one", labelsKey, g1.ID); err != nil {
		t.Fatal(err)
	}
	if resp, _ := h.postWebhook(t, "workflow_job", "group-queue", webhookJob("queued", 89001, jobLabels, "", "")); resp.StatusCode != 202 {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	req := readCapacityRequest(t, conn1)
	if req.Repository != "acme/one" || req.Desired != 1 {
		t.Fatalf("group 1 request = %+v", req)
	}
	sendAgentMessage(t, conn1, "capacity.accepted", capacityAckPayload{
		Repository: req.Repository, Labels: req.Labels, Count: 1,
	})
	key := poolKey("acme/one", req.Labels)
	waitAllocation(t, h, a1.AgentID, key, 1)
	h.app.jobMu.Lock()
	otherAlloc := h.app.allocations[a2.AgentID][key]
	h.app.jobMu.Unlock()
	if otherAlloc != 0 {
		t.Fatalf("agent outside the group received capacity: %d", otherAlloc)
	}

	// Moving the target to group 2 releases group 1 and allocates group 2.
	if _, err := h.store.SetPoolGroup(ctx, 1, "acme/one", labelsKey, g2.ID); err != nil {
		t.Fatal(err)
	}
	h.app.scheduleUserJobs(1)
	release := readCapacityRequest(t, conn1)
	if release.Repository != "acme/one" || release.Desired != 0 {
		t.Fatalf("release request = %+v", release)
	}
	next := readCapacityRequest(t, conn2)
	if next.Repository != "acme/one" || next.Desired != 1 {
		t.Fatalf("group 2 request = %+v", next)
	}
	sendAgentMessage(t, conn2, "capacity.accepted", capacityAckPayload{
		Repository: next.Repository, Labels: next.Labels, Count: 1,
	})
	waitAllocation(t, h, a2.AgentID, key, 1)
	waitAllocation(t, h, a1.AgentID, key, 0)
}
