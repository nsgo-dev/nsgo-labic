package main

import (
	"net/http"
	"testing"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/cloudapi/sandbox"
)

// waitingBuild is a server with build 50, which waits for an approval, in a workspace where ada has a role.
func waitingBuild(role cloudapi.Role) *sandbox.Server {
	cloud := sandbox.New("ada")
	cloud.Now = team().Now
	addTeam(cloud, role)
	cloud.AddBuild(cloudapi.BuildDetail{
		Build:  cloudapi.Build{Number: 50, Workspace: "w1", Repository: "acme/notes", Ref: "v1.2.0", CommitSHA: "0123456789", Target: "ios", Channel: cloudapi.ChannelStore, Status: cloudapi.BuildAwaitingApproval, CreatedBy: "lin", CreatedAt: today},
		Reason: "An owner or admin of the workspace has to approve this build before it gets the signing credentials.", SignedWith: []string{"Apple Distribution", "API_KEY"},
	})
	return cloud
}

func TestApproveBuild(t *testing.T) {
	h := start(t, setup{cloud: waitingBuild(cloudapi.RoleAdmin)})
	h.openBuild("50")
	h.wait("id:approve")
	h.says("id:status", "Waiting for approval")
	h.wait("text:Apple Distribution")
	h.wait("text:API_KEY")
	h.gone("id:cancel")
	h.gone("id:reason")
	choice := 0
	h.OnAlert = func(core.AlertConfig) int { return choice }
	h.Press("id:approve")
	if n := h.net.count(http.MethodPost, "/approve"); n != 0 {
		t.Fatalf("%d requests although the user did not approve", n)
	}
	choice = 1
	h.Press("id:approve")
	h.says("id:status", "Queued")
	h.says("id:approved-by", "ada")
	h.gone("id:approve")
	h.wait("id:cancel")
	h.wait("id:open-log")
}

func TestRejectBuild(t *testing.T) {
	h := start(t, setup{cloud: waitingBuild(cloudapi.RoleOwner), locale: "zh-Hans"})
	h.openBuild("50")
	h.wait("id:reject")
	h.Press("id:reject")
	h.AnswerInput("分支不对", 1)
	h.says("id:status", "已取消")
	h.says("id:reason", "由 ada 拒绝：分支不对")
	h.gone("id:reject")
}

func TestRejectWithoutAReason(t *testing.T) {
	h := start(t, setup{cloud: waitingBuild(cloudapi.RoleOwner)})
	h.openBuild("50")
	h.wait("id:reject")
	h.Press("id:reject")
	h.AnswerInput("", 1)
	h.says("id:reason", "Rejected by ada.")
}

// TestDeveloperWaitsForAnApproval shows who has to decide, and nothing to decide with.
func TestDeveloperWaitsForAnApproval(t *testing.T) {
	h := start(t, setup{cloud: waitingBuild(cloudapi.RoleDeveloper), locale: "zh-Hans"})
	h.openBuild("50")
	h.wait("text:Apple Distribution")
	h.says("id:reason", "需要所有者或管理员批准此构建。")
	h.gone("id:approve")
	h.wait("id:cancel")
}
