# Agents and prompts

Nothing about Bosun is specific to one coding agent. `claude`, `codex`, `gemini`, `aider` and `opencode` all have built-in presets, which `bosun agents` lists, and any other command-line agent can be configured by hand with an `[agent.<name>]` table. With no `default_agent` set, Bosun assumes `claude`, and `bosun new --agent` picks another for one task.

## Configuring an agent

An `[agent.<name>]` table defines a new agent, or overrides any field of a preset with the same name, leaving the rest of the preset alone:

```toml
[agent.myagent]
cmd              = "myagent"
args             = ["--yolo"]
env              = { MYAGENT_THEME = "dark" }
prompt_mode      = "send_keys"
ready_pattern    = '>\s*$'
waiting_patterns = ['\(y/n\)']
```

| Field | What it does |
| --- | --- |
| `cmd`, `args` | the command and arguments that start the agent |
| `env` | extra environment variables for the agent; `$NAME` and `${NAME}` in a value expand from the environment the agent is launched from (unset ones to empty), and `$$` is a literal `$` |
| `prompt_mode` | how the prompt reaches it: `argv` as arguments, `stdin` on standard input, or `send_keys` typed into the pane once it is ready |
| `prompt_args` | for `argv`, the arguments that carry the prompt, which must include `{prompt}` |
| `ready_pattern`, `ready_timeout` | for `send_keys`, the screen text that means the agent is ready for the prompt, and how long to wait for it (default `20s`) |
| `busy_patterns` | screen text that means the agent is working, which keeps it `running` |
| `waiting_patterns` | screen text that means the agent wants you, which marks it `waiting` |
| `label_model`, `label_cmd` | the model and command a [topic check](#topic-checks) runs |
| `add_dir_args` | arguments that let the agent use (read and edit) the task's [uploads](configuration.md#uploading-files-from-your-laptop) without asking, `{dir}` standing for that folder. At least one word must contain `{dir}`, and no word may be empty. The claude preset uses `["--allowedTools", "Read(/{dir}/**)", "Edit(/{dir}/**)"]`, two permission rules for that folder; set `[]` to drop it, for example when `cmd` is a wrapper that does not accept `--allowedTools` |
| `resume_args` | arguments that continue the agent's last conversation, used on a restart in place of the prompt. The claude preset uses `["--continue"]`, and only when claude has a conversation saved for the task's worktree, since `--continue` with none exits at once. For any other agent, Bosun can't check for a saved conversation, so a restart always uses these arguments. Set `[]` to always start over |

Bosun adds `add_dir_args` after the prompt. If `args` contains `"--"`, or `prompt_args` does with `prompt_mode = "argv"`, those words would become prompt text, so Bosun drops the preset's `add_dir_args` and refuses your own; set `add_dir_args = []` or remove the `"--"`. Without `add_dir_args`, the agent asks before it reads uploads.

The claude preset uses permission rules, not `--add-dir`, because Claude Code asks you to trust every new folder passed to `--add-dir`, which would be once per task. If you set `add_dir_args = ["--add-dir", "{dir}"]` yourself, remove that line to stop the question. In a word that holds more than `{dir}`, as in those rules, Bosun treats the path as part of a glob pattern and puts a backslash before any `*`, `?`, `[`, `]` or `\` in it; a word that is only `{dir}` gets the path unchanged. When the folder is reached through a symbolic link, Bosun adds the arguments a second time for the resolved path.

Every pattern is a regular expression matched against the last five non-empty lines of the agent's screen as `tmux capture-pane` returns it, so a pattern has to match text that stays near the bottom while that state lasts, such as a key hint under a prompt, rather than a question drawn above it.

## Prompts that start with a dash

For an agent that takes its prompt as a command-line argument (`prompt_mode = "argv"`, which the `claude` and `codex` presets use), a prompt starting with a dash would otherwise reach the agent as a flag instead of a prompt. Bosun refuses to create the task rather than let that happen silently; start the prompt with a word instead.

## Codex

The `codex` preset passes the prompt as an argument and adds `-c` flags that make Codex ring the terminal bell when it finishes a turn or wants an approval. Bosun's bell notifications rely on that bell. Setting `args` in `[agent.codex]` replaces those flags, so start your own list with them if you still want the bell:

```toml
[agent.codex]
args = ["-c", "tui.notifications=true", "-c", "tui.notification_method=bel", "-c", "tui.notification_condition=always"]
```

Keep Codex on `prompt_mode = "argv"`. With `send_keys`, Codex reads the Enter that follows the typed prompt as part of a paste, so the prompt sits in its input box unsent.

The first task in a repo stops at Codex's folder trust prompt, which shows as `waiting`. Codex remembers the answer for the main repo, so later tasks in the same repo start straight away.

## Topic checks

With `auto_name` set to `"follow"` or `"suggest"`, Bosun asks each task's agent now and then whether the session has moved on from its label (see [Working with tasks](tasks.md#starting-a-task)). The check runs the agent's `label_cmd` on its `label_model`, a small model, so each check costs one short call. Presets that know a small model check out of the box:

| Preset | `label_model` | `label_cmd` |
| --- | --- | --- |
| `claude` | `haiku` | built in |
| `codex` | `gpt-6-luna` | built in |
| `gemini` | none, set one to turn checks on | built in |
| `aider`, `opencode` | none | none, set both |

In `label_cmd`, `{model}` becomes `label_model` and `{prompt}` becomes the question, and either may sit inside a larger argument such as `--model={model}`. A `label_cmd` has to contain `{prompt}` whenever `label_model` is set. An empty `label_model` turns checks off for that agent, and setting one in `[agent.<name>]` replaces the preset's while keeping its command:

```toml
[agent.claude]
label_model = "sonnet"

[agent.gemini]
label_model = "your-small-model"   # the preset has a label_cmd

[agent.aider]
label_model = "your-small-model"
label_cmd   = ["aider", "--model", "{model}", "--message", "{prompt}"]
```

The command runs in the system temp directory rather than the task's worktree, so no project instructions or hooks load, and it has two minutes to finish. It must print only the answer, a single JSON object; Bosun tolerates a code fence or a line of prose around it, but not an agent that echoes the question or streams progress to standard output. A check that fails leaves the label alone and waits out `topic_interval` before trying again, and the dashboard's message line shows why it failed.

## Patterns for a custom agent

If you configure an agent that is not one of the built-in presets, its `ready_pattern`, `busy_patterns` and `waiting_patterns` all match against what `tmux capture-pane` returns, and tmux strips trailing spaces from every captured line. A pattern ending in a literal space before `$` will never match a real prompt; anchor with something like `\s*$` instead of a space.
