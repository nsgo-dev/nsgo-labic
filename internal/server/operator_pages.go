package server

import (
	"context"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/i18n"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// operatorPages are the views of the pages for self-hosted runners. pageData holds them.
type operatorPages struct {
	OverviewPage *overviewView
	AgentsPage   *agentsView
	EnrollPage   *enrollView
	GroupsPage   *groupsView
	QueuePage    *queueView
	JobsPage     *jobsView
	JobPage      *jobView
	RunnersPage  *runnersView
	CloudPage    *cloudView
	EventsPage   *eventsView
}

const (
	// overviewAgents and overviewJobs are how many the overview has before it leads to their page.
	overviewAgents, overviewJobs = 8, 5
	// overviewRepos is how many repositories of one installation it names.
	overviewRepos = 12
	// ignoredJobRows is how many jobs without a runner the page for jobs lists.
	ignoredJobRows = 10
)

// mark is a state of an agent, a runner or a job. It uses the glyphs of the builds, so that one shape means one thing on every page.
type mark struct{ Glyph, Word string }

// HTML writes the glyph and the word.
func (m mark) HTML() template.HTML {
	return template.HTML(`<span class="st st-` + m.Glyph + `">` + string(icon("s-"+m.Glyph)) + `<span class="word">` + template.HTMLEscapeString(m.Word) + `</span></span>`)
}

// words writes what the database calls something for people: "cloud_host_stopped" is "Cloud host stopped".
func words(name string) string {
	text := strings.NewReplacer("_", " ", "-", " ").Replace(name)
	if text == "" {
		return ""
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

// labels writes a list of labels that breaks only between two of them.
func labels(list string) template.HTML {
	var text strings.Builder
	for i, label := range strings.Split(list, ",") {
		if i > 0 {
			text.WriteString(",</span><wbr>")
		}
		text.WriteString(`<span class="nowrap">` + template.HTMLEscapeString(label))
	}
	return template.HTML(text.String() + "</span>")
}

// systemOf is the tile of a machine from the system that its agent reports.
func systemOf(os string) string {
	if os == "darwin" {
		return "macos"
	}
	return os
}

// agentRow is a machine that runs jobs.
type agentRow struct {
	store.Agent
	Online bool
	// Active is how many jobs it runs.
	Active int
}

func (a agentRow) System() string { return systemOf(a.OS) }

// Slots is how many jobs it can run at one time.
func (a agentRow) Slots() int { return max(a.MaxJobs, 1) }

func (a agentRow) State() mark {
	switch {
	case a.ProvisionError != "":
		return mark{"error", "Not started"}
	case a.Online && a.Active > 0:
		return mark{"running", "Busy"}
	case a.Online:
		return mark{"succeeded", "Online"}
	case a.LastSeenAt == nil && a.Arch == "":
		return mark{"queued", "Waiting"}
	}
	return mark{"cancelled", "Offline"}
}

// RunsOn is what jobs name to get this machine.
func (a agentRow) RunsOn() string {
	if a.Labels != "" {
		return a.Labels
	}
	return "self-hosted," + a.OS + "," + a.Arch
}

// Profile is what the machine is made of.
func (a agentRow) Profile() string {
	return fmt.Sprintf("%s/%s, %s, %s, %s", a.OS, a.Arch, counted(i18n.English, a.CPUCores, "core", "cores"), a.MemoryType, a.DiskType)
}

// width is a part of a meter, as an attribute of an SVG.
func width(percent float64) string { return fmt.Sprintf("%.1f%%", min(max(percent, 0), 100)) }

func (a agentRow) CPUWidth() string    { return width(a.CPUPercent) }
func (a agentRow) MemoryWidth() string { return width(a.MemoryPercent()) }
func (a agentRow) DiskWidth() string   { return width(a.DiskPercent()) }

// cleanupView is what GitHub or a cloud still has of agents and runners that are gone.
type cleanupView struct {
	Runners []store.AgentRunner
	Agents  []store.Agent
}

func (v cleanupView) Any() bool { return len(v.Runners)+len(v.Agents) > 0 }

// jobRow is a job of GitHub Actions.
type jobRow struct {
	store.Job
	// System is the one of the machine that has the job. It is empty while none has it.
	System string
	// Seconds is how long the job has been running, or waiting before that.
	Seconds int64
}

func (j jobRow) Name() string {
	if j.JobName != "" {
		return j.JobName
	}
	return fmt.Sprintf("Job %d", j.GitHubJobID)
}

// URL is the page of the job on GitHub.
func (j jobRow) URL() string {
	return fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", j.RepositoryFullName, j.RunID, j.GitHubJobID)
}

// Took is the duration of a job that ended.
func (j jobRow) Took() string {
	if j.StartedAt == nil || j.FinishedAt == nil {
		return ""
	}
	return took(j.FinishedAt.Sub(*j.StartedAt))
}

// SoFar is the time of a job that has not ended, when the page was made. A script goes on counting.
func (j jobRow) SoFar() string {
	if j.Job.State.Terminal() {
		return ""
	}
	return took(time.Duration(j.Seconds) * time.Second)
}

// Where is what runs the job.
func (j jobRow) Where() string {
	if j.AgentName == "" && j.RunnerClass != "" {
		return "on-demand"
	}
	return j.AgentName
}

// conclusions are the words for how GitHub says that a job ended, and the glyph of each.
var conclusions = map[string]mark{
	"success": {"succeeded", "Succeeded"}, "failure": {"failed", "Failed"}, "timed_out": {"failed", "Timed out"}, "startup_failure": {"failed", "Failed to start"},
	"cancelled": {"cancelled", "Cancelled"}, "skipped": {"cancelled", "Skipped"}, "neutral": {"cancelled", "Neutral"},
	"stale": {"error", "Stale"}, "action_required": {"error", "Needs action"},
}

func (j jobRow) Mark() mark {
	switch state := j.Job.State; state {
	case store.JobPending:
		return mark{"queued", "Pending"}
	case store.JobAccepted:
		return mark{"launching", "Accepted"}
	case store.JobRunning:
		return mark{"running", "Running"}
	default:
		if m, ok := conclusions[j.Conclusion]; ok {
			return m
		}
		word, glyph := j.Conclusion, "succeeded"
		if word == "" {
			word = string(state)
		}
		if state != store.JobCompleted {
			glyph = string(state)
		}
		return mark{glyph, words(word)}
	}
}

// operator returns the person who opened a page for runners, or leads to the sign-in.
func (s *Server) operator(w http.ResponseWriter, r *http.Request) (store.User, bool) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
	}
	return user, ok
}

// notLoaded answers a page whose content the database did not give.
func (s *Server) notLoaded(w http.ResponseWriter, r *http.Request, what string, err error) {
	slog.ErrorContext(r.Context(), "load page failed", "path", r.URL.Path, "what", what, "error", err)
	s.fail(w, r, http.StatusInternalServerError, "Could not load your "+what+".")
}

// optional logs why a part of a page is missing. The rest of the page matters more.
func optional(ctx context.Context, what string, err error) {
	if err != nil {
		slog.WarnContext(ctx, "load part of a page failed", "what", what, "error", err)
	}
}

func (s *Server) agentRows(agents []store.Agent, active map[int64]int) []agentRow {
	online, rows := s.agents.onlineIDs(), make([]agentRow, 0, len(agents))
	for _, agent := range agents {
		rows = append(rows, agentRow{Agent: agent, Online: online[agent.ID], Active: active[agent.ID]})
	}
	return rows
}

func (s *Server) jobRows(jobs []store.Job, agents []store.Agent) []jobRow {
	rows := make([]jobRow, 0, len(jobs))
	for _, job := range jobs {
		row, since := jobRow{Job: job}, job.CreatedAt
		if job.StartedAt != nil {
			since = *job.StartedAt
		}
		row.Seconds = max(int64(s.now().Sub(since)/time.Second), 0)
		if class, ok := s.cfg.Runners.Class(job.RunnerClass); ok {
			row.System = class.OS
		} else if job.AgentID != nil {
			if at := slices.IndexFunc(agents, func(a store.Agent) bool { return a.ID == *job.AgentID }); at >= 0 {
				row.System = systemOf(agents[at].OS)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func (s *Server) cleanupOf(ctx context.Context, userID int64) cleanupView {
	view, err := cleanupView{}, error(nil)
	view.Agents, err = s.store.CleanupAgentsByUser(ctx, userID)
	optional(ctx, "agents to clean up", err)
	view.Runners, err = s.store.AgentRunnersPendingRemovalByUser(ctx, userID)
	optional(ctx, "runners to clean up", err)
	return view
}

// allAgents are the agents of a person and those of the platform, which can both have jobs of the person.
func (s *Server) allAgents(ctx context.Context, userID int64) (own, all []store.Agent, err error) {
	if own, err = s.store.AgentsByUser(ctx, userID); err != nil {
		return nil, nil, err
	}
	platform, err := s.store.PlatformAgents(ctx)
	optional(ctx, "platform agents", err)
	return own, append(slices.Clone(own), platform...), nil
}

// overviewView is the first page for runners: what needs a person, what runs and what waits.
type overviewView struct {
	Cleanup cleanupView
	// Broken are cloud hosts that did not start.
	Broken []agentRow
	// Ignored is the number of jobs that nothing runs.
	Ignored int
	Stats   runnerStats
	Agents  []agentRow
	// Total and Online count the agents, and Pending the jobs that wait.
	Total, Online, Pending int
	Balance                int64
	Pools                  []poolView
	Jobs                   []jobRow
	Connections            []connection
}

// NeedsAction reports whether something waits for a person.
func (v overviewView) NeedsAction() bool {
	return v.Cleanup.Any() || len(v.Broken) > 0 || v.Ignored > 0
}

// connection is an installation of the GitHub App with the repositories that the person sees.
type connection struct {
	store.Installation
	Repos []store.Repository
	// More is how many repositories the list leaves out.
	More int
}

func connections(installations []store.Installation, repos []store.Repository) []connection {
	out := make([]connection, 0, len(installations))
	for _, installation := range installations {
		c := connection{Installation: installation}
		for _, repo := range repos {
			switch {
			case repo.InstallationID != installation.ID:
			case len(c.Repos) == overviewRepos:
				c.More++
			default:
				c.Repos = append(c.Repos, repo)
			}
		}
		out = append(out, c)
	}
	return out
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	user, ok := s.operator(w, r)
	if !ok {
		return
	}
	ctx, view := r.Context(), &overviewView{Cleanup: s.cleanupOf(r.Context(), user.ID)}
	installations, err := s.store.InstallationsByUser(ctx, user.ID)
	if err != nil {
		s.notLoaded(w, r, "repositories", err)
		return
	}
	repos, err := s.store.RepositoriesByUser(ctx, user.ID)
	if err != nil {
		s.notLoaded(w, r, "repositories", err)
		return
	}
	view.Connections = connections(installations, repos)
	if view.Balance, err = s.store.Balance(ctx, user.ID); err != nil {
		s.notLoaded(w, r, "credits", err)
		return
	}
	own, all, err := s.allAgents(ctx, user.ID)
	if err != nil {
		s.notLoaded(w, r, "agents", err)
		return
	}
	active, err := s.store.ActiveJobsByUser(ctx, user.ID)
	optional(ctx, "active jobs", err)
	view.Agents, view.Total = s.agentRows(own, activeAgentJobs(active)), len(own)
	for _, agent := range view.Agents {
		if agent.Online {
			view.Online++
		}
		if agent.ProvisionError != "" {
			view.Broken = append(view.Broken, agent)
		}
	}
	view.Agents = view.Agents[:min(len(view.Agents), overviewAgents)]
	jobs, _, err := s.store.JobsPageByUser(ctx, user.ID, overviewJobs, 0)
	if err != nil {
		s.notLoaded(w, r, "jobs", err)
		return
	}
	view.Jobs = s.jobRows(jobs, all)
	pending, err := s.store.PendingJobs(ctx, user.ID)
	optional(ctx, "pending jobs", err)
	view.Pending = len(pending)
	open, err := s.store.MachinesByUser(ctx, user.ID, s.now())
	optional(ctx, "runner machines", err)
	view.Pools = s.poolViews(pending, all, open)
	ignored, err := s.store.IgnoredJobsByUser(ctx, user.ID, ignoredJobRows)
	optional(ctx, "ignored jobs", err)
	view.Ignored = len(ignored)
	if _, view.Stats, _, err = s.runnerViews(ctx, user.ID); err != nil {
		s.notLoaded(w, r, "runners", err)
		return
	}
	s.render(w, r, "dashboard", pageData{
		Status: http.StatusOK, User: &user, ActiveNav: "dashboard", CSRF: s.ensureCSRF(w, r), operatorPages: operatorPages{OverviewPage: view},
	})
}

// agentsView is the list of the machines that run jobs.
type agentsView struct {
	Cleanup cleanupView
	Rows    []agentRow
	Groups  []store.AgentGroup
	Pager   pagerView
}

func (s *Server) handleAgentsPage(w http.ResponseWriter, r *http.Request) {
	user, ok := s.operator(w, r)
	if !ok {
		return
	}
	ctx, view := r.Context(), &agentsView{Cleanup: s.cleanupOf(r.Context(), user.ID)}
	agents, pager, err := pagedList(r, "/agents", "page", "", "Agents pagination", func(limit, offset int) ([]store.Agent, int, error) {
		return s.store.AgentsPageByUser(ctx, user.ID, limit, offset)
	})
	if err != nil {
		s.notLoaded(w, r, "agents", err)
		return
	}
	if view.Groups, err = s.store.AgentGroupsByUser(ctx, user.ID); err != nil {
		s.notLoaded(w, r, "agent groups", err)
		return
	}
	active, err := s.store.ActiveJobsByUser(ctx, user.ID)
	optional(ctx, "active jobs", err)
	view.Rows, view.Pager = s.agentRows(agents, activeAgentJobs(active)), pager
	s.render(w, r, "agents", pageData{
		Status: http.StatusOK, User: &user, ActiveNav: "agents", CSRF: s.ensureCSRF(w, r), operatorPages: operatorPages{AgentsPage: view},
	})
}

// enrollView has the token of a new agent, which the server shows once.
type enrollView struct {
	Token                   string
	Command, WindowsCommand string
	ExpiresAt               time.Time
}

// groupsView is the page of the groups of agents, and of the pools that only one group serves.
type groupsView struct {
	Rows  []groupRow
	Pools []store.PoolGroup
	Repos []store.Repository
	// Form has what was typed into a refused form. Its ID is group or pool.
	Form formState
}

type groupRow struct {
	store.AgentGroup
	Agents []agentRow
	Pools  int
}

func (s *Server) handleGroupsPage(w http.ResponseWriter, r *http.Request) {
	if user, ok := s.operator(w, r); ok {
		s.renderGroups(w, r, user, formState{})
	}
}

func (s *Server) renderGroups(w http.ResponseWriter, r *http.Request, user store.User, form formState) {
	ctx, view := r.Context(), &groupsView{Form: form}
	groups, err := s.store.AgentGroupsByUser(ctx, user.ID)
	if err != nil {
		s.notLoaded(w, r, "agent groups", err)
		return
	}
	if view.Pools, err = s.store.PoolGroupsByUser(ctx, user.ID); err != nil {
		s.notLoaded(w, r, "agent groups", err)
		return
	}
	if view.Repos, err = s.store.RepositoriesByUser(ctx, user.ID); err != nil {
		s.notLoaded(w, r, "repositories", err)
		return
	}
	agents, err := s.store.AgentsByUser(ctx, user.ID)
	optional(ctx, "agents", err)
	for _, group := range groups {
		row := groupRow{AgentGroup: group}
		for _, agent := range agents {
			if agent.HasGroup(group.ID) {
				row.Agents = append(row.Agents, agentRow{Agent: agent})
			}
		}
		for _, pool := range view.Pools {
			if pool.GroupID == group.ID {
				row.Pools++
			}
		}
		view.Rows = append(view.Rows, row)
	}
	s.render(w, r, "groups", pageData{
		Status: form.status(), User: &user, ActiveNav: "groups", CSRF: s.ensureCSRF(w, r), operatorPages: operatorPages{GroupsPage: view},
	})
}

// refuseGroup shows a refused form of the page for groups again.
func (s *Server) refuseGroup(w http.ResponseWriter, r *http.Request, user store.User, id string, code cloudapi.Code, field, message string) {
	s.renderGroups(w, r, user, formState{Section: "groups", ID: id, Refused: refuseField(code, field, message), values: r.PostForm})
}

// queueView is the page of what waits: the pools, and the jobs in them from the oldest.
type queueView struct {
	Pools []poolView
	Jobs  []jobRow
}

func (s *Server) handleQueuePage(w http.ResponseWriter, r *http.Request) {
	user, ok := s.operator(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	pending, err := s.store.PendingJobs(ctx, user.ID)
	if err != nil {
		s.notLoaded(w, r, "jobs", err)
		return
	}
	_, all, err := s.allAgents(ctx, user.ID)
	if err != nil {
		s.notLoaded(w, r, "agents", err)
		return
	}
	machines, err := s.store.MachinesByUser(ctx, user.ID, s.now())
	optional(ctx, "runner machines", err)
	s.render(w, r, "queue", pageData{
		Status: http.StatusOK, User: &user, ActiveNav: "queue", CSRF: s.ensureCSRF(w, r),
		operatorPages: operatorPages{QueuePage: &queueView{Pools: s.poolViews(pending, all, machines), Jobs: s.jobRows(pending, all)}},
	})
}

// jobsView is the list of jobs, from the newest.
type jobsView struct {
	Days  []dayRows[jobRow]
	Pager pagerView
	// Ignored are jobs that GitHub announced and nothing here runs.
	Ignored []store.IgnoredJob
	// OnDemand is set when jobs can ask for a machine of their own.
	OnDemand bool
}

// dayRows are the rows of a list that are of one day.
type dayRows[T any] struct {
	Day  time.Time
	Rows []T
}

// byDay puts rows that follow each other on one day together.
func byDay[T any](rows []T, at func(T) time.Time) []dayRows[T] {
	out := []dayRows[T]{}
	for _, row := range rows {
		if day := dayOf(at(row)); len(out) == 0 || !out[len(out)-1].Day.Equal(day) {
			out = append(out, dayRows[T]{Day: day})
		}
		last := &out[len(out)-1]
		last.Rows = append(last.Rows, row)
	}
	return out
}

func dayOf(t time.Time) time.Time {
	year, month, day := t.UTC().Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func (s *Server) handleJobsPage(w http.ResponseWriter, r *http.Request) {
	user, ok := s.operator(w, r)
	if !ok {
		return
	}
	ctx, view := r.Context(), &jobsView{OnDemand: s.cfg.Runners.Enabled()}
	jobs, pager, err := pagedList(r, "/jobs", "page", "", "Jobs pagination", func(limit, offset int) ([]store.Job, int, error) {
		return s.store.JobsPageByUser(ctx, user.ID, limit, offset)
	})
	if err != nil {
		s.notLoaded(w, r, "jobs", err)
		return
	}
	_, all, err := s.allAgents(ctx, user.ID)
	optional(ctx, "agents", err)
	view.Pager = pager
	view.Days = byDay(s.jobRows(jobs, all), func(j jobRow) time.Time { return j.CreatedAt })
	view.Ignored, err = s.store.IgnoredJobsByUser(ctx, user.ID, ignoredJobRows)
	optional(ctx, "ignored jobs", err)
	s.render(w, r, "jobs", pageData{
		Status: http.StatusOK, User: &user, ActiveNav: "jobs", CSRF: s.ensureCSRF(w, r), operatorPages: operatorPages{JobsPage: view},
	})
}

// eventsView is what happened in the account, from the newest.
type eventsView struct {
	Days  []dayRows[store.AuditEvent]
	Pager pagerView
}

func (s *Server) handleEventsPage(w http.ResponseWriter, r *http.Request) {
	user, ok := s.operator(w, r)
	if !ok {
		return
	}
	events, pager, err := pagedList(r, "/events", "page", "", "Events pagination", func(limit, offset int) ([]store.AuditEvent, int, error) {
		return s.store.AuditPageByUser(r.Context(), user.ID, limit, offset)
	})
	if err != nil {
		s.notLoaded(w, r, "events", err)
		return
	}
	view := &eventsView{Days: byDay(events, func(e store.AuditEvent) time.Time { return e.CreatedAt }), Pager: pager}
	s.render(w, r, "events", pageData{
		Status: http.StatusOK, User: &user, ActiveNav: "events", CSRF: s.ensureCSRF(w, r), operatorPages: operatorPages{EventsPage: view},
	})
}
