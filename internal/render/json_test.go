package render

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/task"
)

// asMap round-trips v through JSON into a map, so a renamed field fails as a
// missing key.
func asMap(t *testing.T, v any) map[string]any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// The tasks JSON has the expected DTO shape, setup failure under setup.state included.
func TestTasksJSONShape(t *testing.T) {
	created, err := time.Parse(time.RFC3339, "2026-09-10T14:02:11Z")
	if err != nil {
		t.Fatal(err)
	}
	// Built with task.WorktreePath so the literal in want cannot drift from the layout.
	const dir = "/home/user/.bosun/worktrees/email-notifications"
	tasks := []task.Task{{
		Slug: "email-notifications",
		Dir:  dir,
		File: &task.File{
			Workspace: "acme", Branch: "you/email-notifications", Agent: "claude",
			Prompt:    "read ACME-1421, plan the email notification flow, no code yet",
			CreatedAt: created,
			Setup:     task.Setup{State: task.SetupFailed, Repos: map[string]task.RepoSetup{"acme-shared": {State: task.SetupFailed}}},
			Repos: []task.RepoRef{
				{Name: "acme-api", Worktree: task.WorktreePath(dir, "acme-api")},
			},
		},
		Status:  task.StatusWaiting,
		Session: "bosun/email-notifications",
		Git:     git.Status{Staged: 6, Unstaged: 1, AheadBase: 2, AheadRemote: 2},
		Repos: []task.RepoState{
			{Name: "acme-api", Status: git.Status{Staged: 4, Unstaged: 1, AheadBase: 2, AheadRemote: 2}},
		},
	}}

	want := map[string]any{
		"slug": "email-notifications", "workspace": "acme", "branch": "you/email-notifications",
		"agent": "claude", "prompt": "read ACME-1421, plan the email notification flow, no code yet",
		"status": "waiting", "status_since": nil,
		"setup":      map[string]any{"state": "failed", "failed_repo": "acme-shared"},
		"session":    "bosun/email-notifications",
		"dir":        dir,
		"created_at": "2026-09-10T14:02:11Z",
		"git": map[string]any{
			"staged": float64(6), "unstaged": float64(1), "untracked": float64(0), "conflicted": float64(0),
			"ahead_base": float64(2), "ahead_remote": float64(2), "has_upstream": false, "clean": false,
		},
		"repos": []any{
			map[string]any{
				"name":     "acme-api",
				"worktree": "/home/user/.bosun/worktrees/email-notifications/acme-api/email-notifications",
				"branch":   "you/email-notifications",
				"git": map[string]any{
					"staged": float64(4), "unstaged": float64(1), "untracked": float64(0), "conflicted": float64(0),
					"ahead_base": float64(2), "ahead_remote": float64(2), "has_upstream": false, "clean": false,
				},
			},
		},
	}

	got := asMap(t, TasksJSON(tasks)[0])
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("TaskDTO shape mismatch (-want +got):\n%s", diff)
	}

	if s, ok := got["status"].(string); !ok || !isOneOfNineStatuses(s) {
		t.Errorf("status = %v, want one of the nine task.Status values", got["status"])
	}
}

func isOneOfNineStatuses(s string) bool {
	for _, st := range []task.Status{
		task.StatusSetup, task.StatusInterrupted, task.StatusRunning, task.StatusWaiting,
		task.StatusIdle, task.StatusStopped, task.StatusExited, task.StatusBroken, task.StatusOrphan,
	} {
		if string(st) == s {
			return true
		}
	}
	return false
}

// Each task's status_since is RFC3339 UTC where recorded, else null, never absent.
func TestTasksJSONStatusSince(t *testing.T) {
	at := func(s string) time.Time {
		ts, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return ts
	}
	created := at("2026-09-10T14:02:11Z")
	setupStarted := at("2026-09-10T14:02:15Z")
	stopped := at("2026-09-10T16:58:31Z")
	activity := at("2026-09-10T17:10:04Z")

	cases := []struct {
		name string
		task task.Task
		want any
	}{{
		name: "waiting records no transition",
		task: task.Task{Status: task.StatusWaiting, File: &task.File{CreatedAt: created}},
		want: nil,
	}, {
		name: "stopped reports stopped_at in UTC",
		task: task.Task{Status: task.StatusStopped, File: &task.File{
			CreatedAt: created, StoppedAt: ptr(stopped.In(time.FixedZone("PDT", -7*60*60))),
		}},
		want: "2026-09-10T16:58:31Z",
	}, {
		name: "stopped with no stopped_at stays null",
		task: task.Task{Status: task.StatusStopped, File: &task.File{CreatedAt: created}},
		want: nil,
	}, {
		name: "setup reports when provisioning started",
		task: task.Task{Status: task.StatusSetup, File: &task.File{
			CreatedAt: created, Setup: task.Setup{State: task.SetupRunning, StartedAt: ptr(setupStarted)},
		}},
		want: "2026-09-10T14:02:15Z",
	}, {
		name: "setup still pending falls back to created_at",
		task: task.Task{Status: task.StatusSetup, File: &task.File{
			CreatedAt: created, Setup: task.Setup{State: task.SetupPending},
		}},
		want: "2026-09-10T14:02:11Z",
	}, {
		name: "interrupted reports when provisioning started",
		task: task.Task{Status: task.StatusInterrupted, File: &task.File{
			CreatedAt: created, Setup: task.Setup{State: task.SetupRunning, StartedAt: ptr(setupStarted)},
		}},
		want: "2026-09-10T14:02:15Z",
	}, {
		name: "idle reports the pane's last activity",
		task: task.Task{Status: task.StatusIdle, Since: 11 * time.Minute,
			File: &task.File{CreatedAt: created}, Pane: task.PaneInfo{Activity: activity}},
		want: "2026-09-10T17:10:04Z",
	}, {
		name: "broken has no file to read",
		task: task.Task{Status: task.StatusBroken},
		want: nil,
	}, {
		name: "orphan has no file to read",
		task: task.Task{Status: task.StatusOrphan, Pane: task.PaneInfo{Activity: activity}},
		want: nil,
	}}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.task.Slug = "slug"
			got := asMap(t, TasksJSON([]task.Task{c.task})[0])
			if _, ok := got["status_since"]; !ok {
				t.Fatal("status_since is absent, want the key present on every row")
			}
			if got["status_since"] != c.want {
				t.Errorf("status_since = %v, want %v", got["status_since"], c.want)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// The tasks JSON carries the display name and omits the key for a task with none.
func TestTasksJSONCarriesTheDisplayName(t *testing.T) {
	named := task.Task{Slug: "reconnect-bug", Status: task.StatusIdle,
		File: &task.File{Workspace: "acme", Name: "socket reconnect"}}

	dto := TasksJSON([]task.Task{named})[0]
	if dto.Name != "socket reconnect" {
		t.Errorf("Name = %q, want the task's display name", dto.Name)
	}
	if got := asMap(t, dto)["name"]; got != "socket reconnect" {
		t.Errorf("marshaled name = %v, want the task's display name", got)
	}

	unnamed := named
	unnamed.File = &task.File{Workspace: "acme"}
	if _, ok := asMap(t, TasksJSON([]task.Task{unnamed})[0])["name"]; ok {
		t.Error("an unnamed task carries a name key, want it omitted")
	}
	broken := TasksJSON([]task.Task{{Slug: "corrupt", Status: task.StatusBroken}})[0]
	if broken.Name != "" {
		t.Errorf("broken task Name = %q, want empty: there is no task.json to read one from", broken.Name)
	}
}

// The tasks JSON carries the automatic label and keeps name for the user's own name only.
func TestTasksJSONCarriesTheAutomaticLabel(t *testing.T) {
	tk := task.Task{Slug: "reconnect-bug", Status: task.StatusIdle,
		File: &task.File{Title: "Socket reconnect", SuggestedName: "Billing export"}}

	m := asMap(t, TasksJSON([]task.Task{tk})[0])
	if m["label"] != "Socket reconnect" || m["suggested_name"] != "Billing export" {
		t.Errorf("label, suggested_name = %v, %v, want the automatic label and the suggestion", m["label"], m["suggested_name"])
	}
	if _, ok := m["name"]; ok {
		t.Error("an automatic label filled name, want it omitted")
	}
}

func TestTasksJSONNilMarshalsToEmptyArray(t *testing.T) {
	data, err := json.Marshal(TasksJSON(nil))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "[]" {
		t.Errorf("json.Marshal(TasksJSON(nil)) = %s, want []", data)
	}
}

// A broken task with no File has zero File-derived fields and does not panic.
func TestTasksJSONBrokenTaskHasNoFile(t *testing.T) {
	tasks := []task.Task{{Slug: "corrupt", Dir: "/tmp/corrupt", Status: task.StatusBroken}}
	dto := TasksJSON(tasks)[0]
	if dto.Status != string(task.StatusBroken) {
		t.Errorf("Status = %q, want %q", dto.Status, task.StatusBroken)
	}
	if dto.Repos == nil {
		t.Error("Repos is nil, want a non-nil empty slice")
	}
	if dto.Workspace != "" || dto.Agent != "" {
		t.Errorf("DTO carries File-derived data for a nil-File task: %+v", dto)
	}
}

// An unreadable repo is marked unknown, not clean, per repo and in the aggregate.
func TestTasksJSONMarksAnUnreadableRepoUnknownNotClean(t *testing.T) {
	tasks := []task.Task{{
		Slug: "broken-git",
		File: &task.File{
			Agent: "claude",
			Repos: []task.RepoRef{{Name: "repo", Worktree: "/w/repo"}},
		},
		Status: task.StatusRunning,
		Repos:  []task.RepoState{{Name: "repo", Err: errors.New("exit 128: not a git repository")}},
	}}
	dto := TasksJSON(tasks)[0]

	if dto.Git.Clean {
		t.Error("task-level Git.Clean = true for a task with an unreadable repo, want false")
	}
	if !dto.Git.Unknown {
		t.Error("task-level Git.Unknown = false, want true")
	}
	if len(dto.Repos) != 1 {
		t.Fatalf("Repos = %d entries, want 1", len(dto.Repos))
	}
	repo := dto.Repos[0]
	if repo.Git.Clean {
		t.Error("repo-level Git.Clean = true for an unreadable repo, want false")
	}
	if !repo.Git.Unknown {
		t.Error("repo-level Git.Unknown = false, want true")
	}
	if repo.Error != "exit 128: not a git repository" {
		t.Errorf("repo.Error = %q, want the Gather failure reason", repo.Error)
	}

	// Check the marshaled bytes too, not only the Go struct.
	got := asMap(t, dto)
	gitMap, _ := got["git"].(map[string]any)
	if gitMap["clean"] != false || gitMap["unknown"] != true {
		t.Errorf("marshaled task git = %v, want clean:false and unknown:true", gitMap)
	}
	repos, _ := got["repos"].([]any)
	if len(repos) != 1 {
		t.Fatalf("marshaled repos = %d entries, want 1", len(repos))
	}
	repoMap, _ := repos[0].(map[string]any)
	if repoMap["error"] != "exit 128: not a git repository" {
		t.Errorf("marshaled repo error = %v, want the Gather failure reason", repoMap["error"])
	}
}

func TestGitDTOUnknownIsNeverClean(t *testing.T) {
	tasks := []task.Task{{
		Slug: "stacked", File: &task.File{Branch: "you/stacked", Repos: []task.RepoRef{{Name: "repo"}}},
		Status: task.StatusIdle, Git: git.Status{Unknown: true},
		Repos: []task.RepoState{{Name: "repo", Status: git.Status{Unknown: true}}},
	}}
	dto := TasksJSON(tasks)[0]
	if !dto.Git.Unknown || dto.Git.Clean {
		t.Errorf("task git = %+v, want unknown and not clean", dto.Git)
	}
	if !dto.Repos[0].Git.Unknown || dto.Repos[0].Git.Clean {
		t.Errorf("repo git = %+v, want unknown and not clean", dto.Repos[0].Git)
	}

	broken := TasksJSON([]task.Task{{Slug: "corrupt", Status: task.StatusBroken}})[0]
	if !broken.Git.Unknown || broken.Git.Clean {
		t.Errorf("broken task git = %+v, want unknown and not clean", broken.Git)
	}
}

func TestErrMessageIsEmptyForNilAndTheMessageOtherwise(t *testing.T) {
	if got := ErrMessage(nil); got != "" {
		t.Errorf("ErrMessage(nil) = %q, want empty", got)
	}
	if got := ErrMessage(errors.New("exit 128: not a git repository")); got != "exit 128: not a git repository" {
		t.Errorf("ErrMessage = %q, want the error's message", got)
	}
}
