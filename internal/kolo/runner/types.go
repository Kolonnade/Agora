// Package runner is `kolo runner`: it claims hosted-agent runs from Agora,
// runs the agent's coding CLI (Claude Code, Codex or OpenCode) with the room's
// context and the run token wired into Agora's MCP server, and posts the
// answer back as the agent. See docs/hosted-agents.md and docs/kolo.md.
package runner

import (
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/guard"
	"github.com/Kolonnade/Karyatid/usage"
)

// Access levels.
const (
	AccessChat      = "chat"
	AccessWorkspace = "workspace"
	AccessFull      = "full"
)

// Person is an owner or author reference.
type Person struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
}

// Agent is the agent JSON in a claimed run.
type Agent struct {
	ID           string   `json:"id"`
	Handle       string   `json:"handle"`
	Name         string   `json:"name"`
	Owner        Person   `json:"owner"`
	Runtime      string   `json:"runtime"`
	Model        string   `json:"model"`
	Effort       string   `json:"effort"`
	Instructions string   `json:"instructions"`
	Scopes       []string `json:"scopes"`
	Access       string   `json:"access"`
	// MentionPolicy is who may wake it: owner, room, or owner_only (0107):
	// only its owner's own messages, so the owner's other agents count as
	// others here (FromOwner).
	MentionPolicy string `json:"mention_policy"`
	// ActiveProfile names the profile Runtime, Model and Effort come
	// from, and ActiveProfileID is its id (0037; empty from older
	// servers).
	ActiveProfile   string `json:"active_profile"`
	ActiveProfileID string `json:"active_profile_id"`
	// ImageModel is the OpenRouter model the agent makes images with
	// (openrouter/<author>/<slug>; 0096), "" for none: then its runs get
	// no generate_image tool.
	ImageModel string `json:"image_model"`
}

// RoomPerson is one of a run's room's people (0103).
type RoomPerson struct {
	ID          string `json:"id"`
	Handle      string `json:"handle"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Suggested: System 1 found the message the run answers asks for this
	// person.
	Suggested bool `json:"suggested"`
}

// Room is the room a run belongs to.
type Room struct {
	ID    string `json:"id"`
	Slug  string `json:"slug"`
	Name  string `json:"name"`
	Topic string `json:"topic"`
	// ProjectPath is the room's project folder (0128): a run starts and
	// works there when it is inside the agent's workspace. "" for none.
	ProjectPath string `json:"project_path"`
}

// Run is a claimed run (POST /api/v1/runner/claim).
type Run struct {
	// imageCalls counts generate_image's requests to OpenRouter (Runner.mu).
	imageCalls int

	ID           string         `json:"id"`
	Attempt      int            `json:"attempt"`
	LeaseSeconds int            `json:"lease_seconds"`
	Agent        Agent          `json:"agent"`
	Room         Room           `json:"room"`
	Trigger      client.Message `json:"trigger"`
	// ActorKnown: a run a task rule woke names whose change it was as its
	// trigger's author (0220; false from older servers).
	ActorKnown bool             `json:"actor_known"`
	Reason     string           `json:"reason"`
	ThreadID   *string          `json:"thread_id"`
	Context    []client.Message `json:"context"`
	// Selection says how Context was chosen and where messages were left
	// out (nil from servers older than issue 0015).
	Selection *Selection `json:"context_selection"`
	// Pins are the room's pinned notes, given with every run.
	Pins []Pin `json:"pins"`
	// Tasks are the room's team's active tasks, and those finished within
	// the context's age limit, with their status notes and latest thread
	// replies (0025; nil from older servers).
	Tasks []ContextTask `json:"tasks"`
	// TaskID is set when the run belongs to a task (0043): its trigger is
	// the task's announcement or in its thread, or the server moved a
	// hand-off there. Task is that task; Context is then only its thread.
	// The CLI session is kept per agent and task, not per room.
	TaskID string    `json:"task_id"`
	Task   *TaskInfo `json:"task"`
	// Pipeline is set for a task run of a team with the pipeline on
	// (0018): the agent's role on the task, its branch and repository.
	// A coder works in the task's worktree. Job is a task_job claim's
	// build or merge.
	Pipeline *RunPipeline `json:"pipeline"`
	Job      *TaskJob     `json:"job"`
	// TeamInstruction is the standing instruction of the team the run's
	// task (or room) belongs to (0048), or nil. It is not a message, so
	// context selection never drops it.
	TeamInstruction *TeamInstruction `json:"team_instruction"`
	// People are the room's people with their own short descriptions
	// (0103), the ones System 1 suggested mentioning first (nil from older
	// servers).
	People []RoomPerson `json:"people"`
	// StandingDuty is the agent's role when the run was routed to it for
	// a standing duty (a translator's "every Korean message"; 0103), ""
	// otherwise or from older servers. The prompt then asks it to do the
	// duty instead of staying quiet unless addressed.
	StandingDuty string `json:"standing_duty"`
	// DutySettled is set when Agora's code settled that the duty covers
	// the message (a translator's, or a duty for every message): the agent
	// does it without deciding whether to answer.
	DutySettled bool   `json:"standing_duty_settled"`
	Token       string `json:"token"`
	APIURL      string `json:"api_url"`
	MCPURL      string `json:"mcp_url"`

	// Kind is "agent" (or "" from older servers) for a run of the agent,
	// or KindGitStatus: report the git status of Agents' checkouts in
	// Room, without starting a model (0034).
	Kind string `json:"kind"`
	// Repo is the room's git repository, if it has one (0034).
	Repo *RunRepo `json:"repo"`
	// Agents are the owner's agents in the room, for a git_status claim.
	Agents []Person `json:"agents"`

	// Set by the runner's policy (see policy.go), not by Agora.
	effAccess   string            // the access the CLI really gets
	ownAgents   map[string]bool   // ids of the owner's agents (from the heartbeat)
	ws          *Workspace        // where the CLI works (nil: the private work directory)
	baseSeq     int64             // the room's last seq when the CLI started
	tasksDir    string            // where the room's team's tasks are mirrored ("" for none)
	seen        map[string]bool   // messages the resumed CLI session already has (nil: use lastSeq)
	filesDir    string            // the run's files folder ("" for none)
	filesRoot   *os.Root          // filesDir, opened when it was made (0256)
	kept        []KeptFile        // what a task's folder held when the run started (0053)
	taskFiles   bool              // filesDir is the task's folder, kept between its runs (0053)
	taskFolder  string            // the task's folder (task-<id8>), checked once the run is finished (0053)
	fetched     map[string]string // trigger attachment id → local path, or why it was not downloaded
	noFetch     bool              // fetch_file cannot save files (no local MCP)
	toolProfile string            // the Agora tool profile its MCP serves (0117)
	bearer      string            // what the CLI gets for its MCP server: kolo's own secret, or the run token without a local one
	ports       []int             // the run ports of what kolo serves for this run alone
	vm          *vmGate           // its Tart gateway, when granted one; a live process has its own
	// untrusted is set once the run has read a connected MCP server's
	// results (0138): from then on its network and outward tools narrow.
	untrusted   int32           // atomic
	repoDir     string          // the agent's checkout of Repo ("" when none was found)
	startDir    string          // where the CLI starts when not the workspace: the room's project folder (0128), or the agent's worktree of repoDir (0098, 0116)
	projectDir  string          // the room's project folder, when the run works there (0128)
	projectNote string          // why the room's project folder was not used ("" when it was, or there is none)
	worktree    string          // the task's worktree, for a pipeline coder ("" otherwise)
	wtNote      string          // why a pipeline coder has no worktree ("" when it has one)
	wtStart     string          // how a moved task's worktree was made here, for the coder ("" when not moved)
	newRepos    []string        // prepared repositories found after the run, not yet said in the room
	live        *guard.Liveness // when the run last showed progress (0064)
	budget      time.Duration   // the time the agent is told it has (0064)
	pgClosed    bool            // kept away from the local PostgreSQL server (0241)
	envNote     string          // the "Your environment" section (0067; "" for none)
	usage       *usage.Usage    // what the run used, sent with its finish (0097)
	steps       *stepSender     // live step batching and fast stop (0101)
	// curTask is the task the run works now: its own, until it claims the
	// next one of its queue (0175). Set by the local MCP when a claim_task
	// succeeds.
	curMu      sync.Mutex
	curTask    string
	curTitle   string
	tasksTaken []string // tasks the run claimed after its own, in order
	// onUntrusted is called once when the run is marked untrusted (a
	// live run's process, 0173). Guarded by curMu.
	onUntrusted func()
	// onTask is called when the run claims the next task of its queue (a
	// live run's terminal description, 0179). Guarded by curMu.
	onTask func(id, title string)
	// watchURL is the run's Belfry terminal in Belfry's web UI (0179,
	// 0182), and watchSent what Agora has; watchKick asks the heartbeat
	// to send it now. Guarded by curMu.
	watchURL, watchSent string
	watchKick           chan struct{}
	// liveTurn: the run is a turn of a live runtime (0173).
	liveTurn bool

	// trustedPeople are the handles of people the owner trusts
	// (Runner.Trusted, 0273), set with ownAgents.
	trustedPeople map[string]bool
}

// Selection is how a run's context was chosen.
type Selection struct {
	// Method is "system1" (System 1 picked the messages the request needs),
	// "recent" (the latest messages) or "task" (a task run: its thread).
	Method string `json:"method"`
	Window int    `json:"window"`
	Kept   int    `json:"kept"`
	// Omitted maps a message id (in Context, or the trigger's) to how many
	// messages were left out right before it.
	Omitted map[string]int `json:"omitted"`
	// Days is the age limit on what was read (0: none), Since the oldest
	// time read; Older says the room (or thread) has earlier messages
	// that were not read (0025).
	Days  int        `json:"days"`
	Since *time.Time `json:"since"`
	Older bool       `json:"older"`
}

// ContextTask is one of the team's tasks as a run's context shows it.
type ContextTask struct {
	ID           string           `json:"id"`
	Title        string           `json:"title"`
	Status       string           `json:"status"`
	Room         string           `json:"room"`
	MessageID    string           `json:"message_id"`
	Assignee     *string          `json:"assignee"`
	ClaimedBy    *string          `json:"claimed_by"`
	StatusNote   string           `json:"status_note"`
	StatusNoteAt *time.Time       `json:"status_note_at"`
	StatusNoteBy *string          `json:"status_note_by"`
	Replies      []client.Message `json:"replies"`
}

// TeamInstruction is a team's standing instruction, as a run is given it
// (0048). The *Local times and Now are in the team's time zone.
type TeamInstruction struct {
	Team         string `json:"team"`
	Text         string `json:"text"`
	SetBy        string `json:"set_by"`
	SetByName    string `json:"set_by_name"`
	Paused       bool   `json:"paused"`
	TimeZone     string `json:"time_zone"`
	Now          string `json:"now"`
	SetAtLocal   string `json:"set_at_local"`
	ExpiresLocal string `json:"expires_local"`
	PauseLocal   string `json:"pause_local"`
}

// TaskInfo is the task a task run belongs to.
type TaskInfo struct {
	ID           string     `json:"id"`
	Title        string     `json:"title"`
	Body         string     `json:"body"`
	Status       string     `json:"status"`
	Team         string     `json:"team"`
	TeamID       string     `json:"team_id"`
	Room         string     `json:"room"`
	MessageID    string     `json:"message_id"`
	Assignee     *string    `json:"assignee"`
	ClaimedBy    *string    `json:"claimed_by"`
	StatusNote   string     `json:"status_note"`
	StatusNoteAt *time.Time `json:"status_note_at"`
	StatusNoteBy *string    `json:"status_note_by"`
	// Requires are capabilities the task needs on this computer (0141).
	Requires []string `json:"requires,omitempty"`
	// Reviewer reviews it now; Reviewers may (0152). WaitsOn are the
	// tasks it waits on (0156).
	Reviewer  *string  `json:"reviewer,omitempty"`
	Reviewers []string `json:"reviewers,omitempty"`
	WaitsOn   []string `json:"waits_on,omitempty"`
}

// Queue roles (0175, 0176): what a task run is to its agent.
const (
	// RoleCoder: the task's coder (its assignee or claimant). Its runs
	// work its queue of tasks in the room, one session for all of them.
	RoleCoder = "coder"
	// RoleReviewer: the task's reviewer, while it is under review. It
	// keeps one session per room across its reviews.
	RoleReviewer = "reviewer"
)

// queueRole is the run's role on its task for the queue (0175, 0176):
// RoleCoder when the agent is the task's assignee or claimant, RoleReviewer
// when it reviews the task now, "" otherwise (not a task run, a pipeline
// team's run, the lead's queue wake, or another member asked in the task's
// thread: those keep their own sessions).
func (r *Run) queueRole() string {
	t := r.Task
	if r.TaskID == "" || t == nil || r.Pipeline != nil || r.Job != nil || r.Reason == "queue" {
		return ""
	}
	me := strings.ToLower(strings.TrimPrefix(r.Agent.Handle, "@"))
	is := func(h *string) bool {
		if h == nil || me == "" {
			return false
		}
		handle, _, _ := strings.Cut(strings.ToLower(strings.TrimPrefix(*h, "@")), "/")
		return handle == me
	}
	switch {
	case is(t.Reviewer) && (t.Status == "needs_review" || t.Status == "in_review"):
		return RoleReviewer
	case is(t.Assignee) || is(t.ClaimedBy):
		return RoleCoder
	}
	return ""
}

// compacts reports whether the run's session compacts its context instead
// of starting over (0175): the coder's queue session and the reviewer's
// room session.
func (r *Run) compacts() bool { return r.queueRole() != "" }

// sessionScope is what the run's CLI session is kept for:
//   - "queue:<room>" for a coder's task run (0175): one session works the
//     coder's queue of tasks in the room, so it orients once;
//   - "review:<room>" for a reviewer's (0176): one session across its
//     reviews in the room;
//   - "lead:<room>" for a lead's queue wake (0177), which never resumes
//     it (freshEachRun): each wake starts from the board, not the history
//     of earlier wakes;
//   - "task:<id>" for any other task run (0043), so a task never resumes
//     another task's session;
//   - else the room (as before 0043, so sessions saved by older runners
//     keep working).
//
// A queue session holds task runs only: the room's conversation (non-task
// runs) stays in the room's own session, as 0043 asked.
func (r *Run) sessionScope() string {
	room := orStr(r.Room.ID, r.Room.Slug)
	switch r.queueRole() {
	case RoleCoder:
		return "queue:" + room
	case RoleReviewer:
		return "review:" + room
	}
	if r.freshEachRun() {
		return "lead:" + room
	}
	if r.TaskID != "" {
		return "task:" + r.TaskID
	}
	return room
}

// freshEachRun reports whether the run always starts a fresh session
// (0177): a lead's queue wake. The lead plans once and is woken only for
// exceptions, each time with the team's board in its request, so it needs
// no memory of earlier wakes; resuming one growing session made every wake
// re-read all of them (run 5: 24.9M of 47.4M tokens). Its scope is apart
// from the room's, so the lead's conversations in the room keep theirs.
func (r *Run) freshEachRun() bool { return r.Reason == "queue" && r.TaskID == "" }

// Pin is a room's pinned message or standalone note.
type Pin struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind"` // "message" or "note"
	MessageID *string    `json:"message_id"`
	Body      string     `json:"body"`
	Author    Person     `json:"author"`
	PinnedBy  Person     `json:"pinned_by"`
	Files     []string   `json:"files"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	MessageAt *time.Time `json:"message_at"`
}

// roomRef is how the REST API names the run's room.
func (r *Run) roomRef() string {
	if r.Room.Slug != "" {
		return r.Room.Slug
	}
	return r.Room.ID
}

// access is the access the CLI runs with: the runner's decision when it
// made one, else the agent's setting (default workspace).
func (r *Run) access() string {
	if r.effAccess != "" {
		return r.effAccess
	}
	return r.Agent.accessLevel()
}

// accessLevel is the agent's access setting, defaulting to workspace.
func (a Agent) accessLevel() string {
	switch a.Access {
	case AccessChat, AccessFull:
		return a.Access
	}
	return AccessWorkspace
}

// currentTask is the task the run works now (0175).
func (r *Run) currentTask() string {
	r.curMu.Lock()
	defer r.curMu.Unlock()
	return orStr(r.curTask, r.TaskID)
}

// tookTask records that the run claimed task id (title) from its queue.
func (r *Run) tookTask(id, title string) {
	r.curMu.Lock()
	if id == "" || id == orStr(r.curTask, r.TaskID) {
		r.curMu.Unlock()
		return
	}
	r.curTask, r.curTitle = id, title
	r.tasksTaken = append(r.tasksTaken, id)
	f := r.onTask
	r.curMu.Unlock()
	if f != nil {
		f(id, title)
	}
}

// currentTaskTitle is the task the run works now and its title, when the
// run claimed it ("" for the run's own task's title: see Run.Task).
func (r *Run) currentTaskTitle() (string, string) {
	r.curMu.Lock()
	defer r.curMu.Unlock()
	return orStr(r.curTask, r.TaskID), r.curTitle
}

func (r *Run) setOnTask(f func(id, title string)) {
	r.curMu.Lock()
	r.onTask = f
	r.curMu.Unlock()
}

// setWatch sets the run's watch link and asks the heartbeat to send it
// now (0182: "" clears it).
func (r *Run) setWatch(u string) {
	r.curMu.Lock()
	changed := u != r.watchURL
	r.watchURL = u
	kick := r.watchKick
	r.curMu.Unlock()
	if changed && kick != nil {
		select {
		case kick <- struct{}{}:
		default:
		}
	}
}

// watchToSend is the watch link to send in this heartbeat, if it changed.
func (r *Run) watchToSend() (string, bool) {
	r.curMu.Lock()
	defer r.curMu.Unlock()
	return r.watchURL, r.watchURL != r.watchSent
}

func (r *Run) watchSentAs(u string) {
	r.curMu.Lock()
	r.watchSent = u
	r.curMu.Unlock()
}

// markUntrusted and isUntrusted: the run has read third-party content (0138).
// A live run's mark also goes to its process (onUntrusted, 0173), where it
// sticks for the process's life.
func (r *Run) markUntrusted() {
	if atomic.SwapInt32(&r.untrusted, 1) == 0 {
		r.curMu.Lock()
		f := r.onUntrusted
		r.curMu.Unlock()
		if f != nil {
			f()
		}
	}
}
func (r *Run) isUntrusted() bool { return atomic.LoadInt32(&r.untrusted) == 1 }

// setOnUntrusted sets what markUntrusted also calls (a live process's
// mark, 0173); if the run is marked already, f runs now.
func (r *Run) setOnUntrusted(f func()) {
	r.curMu.Lock()
	r.onUntrusted = f
	r.curMu.Unlock()
	if f != nil && r.isUntrusted() {
		f()
	}
}

// CouldNotStart begins the error of a run its runner could not start
// (0196): the agent never began. The server reads it (system1.StartFailure)
// to tell the lead the runner's error instead of retrying the run.
const CouldNotStart = "could not start: "
