package task

// Action names an operation gated on a task's state, so the CLI and the
// dashboard refuse the same things for the same reasons.
type Action string

// The actions a degraded task can refuse. Removal is absent on purpose: it is
// always available as the remedy.
const (
	ActionAttach     Action = "attach"
	ActionShell      Action = "shell"
	ActionStop       Action = "stop"
	ActionRestart    Action = "restart"
	ActionDiff       Action = "diff"
	ActionSetupLog   Action = "setup log"
	ActionRerunSetup Action = "rerun setup"
	ActionRename     Action = "rename"
)

// staleRefuses lists the actions a prunable worktree blocks. Diff and the
// setup log read whatever is still on disk, so they stay allowed.
var staleRefuses = map[Action]bool{ActionAttach: true, ActionShell: true, ActionStop: true, ActionRestart: true, ActionRerunSetup: true}

// degradedReason is why each action is refused on a broken or orphan task.
var degradedReason = map[Action]map[Status]string{
	ActionAttach:     {StatusBroken: "no session to attach to", StatusOrphan: "no session to attach to"},
	ActionShell:      {StatusBroken: "no worktree to open a shell in", StatusOrphan: "no worktree to open a shell in"},
	ActionStop:       {StatusBroken: "nothing to stop", StatusOrphan: "nothing to stop"},
	ActionRestart:    {StatusBroken: "nothing to restart", StatusOrphan: "nothing to restart"},
	ActionDiff:       {StatusBroken: "no worktrees to diff", StatusOrphan: "no worktrees to diff"},
	ActionSetupLog:   {StatusBroken: "task.json unreadable", StatusOrphan: "no task directory"},
	ActionRename:     {StatusBroken: "task.json unreadable", StatusOrphan: "no task directory"},
	ActionRerunSetup: {StatusBroken: "task.json unreadable", StatusOrphan: "no task directory"},
}

// Allow reports whether a applies to t, and the reason to show when not.
// A rerun is refused while setup runs, since two runs share one setup log.
func Allow(a Action, t Task) (ok bool, why string) {
	if t.Prunable && staleRefuses[a] {
		return false, "worktrees are stale"
	}
	if reason := degradedReason[a][t.Status]; reason != "" {
		return false, reason
	}
	if a == ActionRerunSetup && t.Provisioning {
		return false, ErrSetupRunning.Error()
	}
	if a == ActionStop && (t.Status == StatusStopped || t.Status == StatusExited) {
		return false, "already stopped"
	}
	return true, ""
}
