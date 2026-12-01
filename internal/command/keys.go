package command

import (
	"context"
	"fmt"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/tmux"
)

// liveCommandMax caps the cells of a rebound key's command a conflict quotes.
const liveCommandMax = 60

// KeyConflict is an attached key whose live tmux binding is no longer bosun's.
type KeyConflict struct {
	Setting string
	Key     string
	// Live is the command tmux now runs for Key, empty when nothing is bound.
	Live string
}

// Reason says what took the key, without naming the setting.
func (k KeyConflict) Reason() string {
	if k.Live == "" {
		return "unbound in tmux"
	}
	return "rebound in tmux to " + render.Truncate(k.Live, liveCommandMax)
}

// String spells the conflict with its setting, for a warning line.
func (k KeyConflict) String() string {
	return fmt.Sprintf("%s %q is %s", k.Setting, k.Key, k.Reason())
}

// KeyConflicts finds attached keys the running tmux server no longer binds to
// bosun, reading the generated conf so a key bosun never bound is no conflict.
func KeyConflicts(ctx context.Context, env Env) ([]KeyConflict, error) {
	shadowed, err := tmux.ShadowedKeys(ctx, env.Tmux, env.Paths.GeneratedTmuxConf)
	if err != nil {
		return nil, err
	}
	var conflicts []KeyConflict
	for _, s := range shadowed {
		conflicts = append(conflicts, KeyConflict{Setting: settingFor(env.Cfg, s.Key), Key: s.Key, Live: s.Live})
	}
	return conflicts, nil
}

// settingFor names the setting cfg binds key to, or "unknown" for a key only an
// older conf held.
func settingFor(cfg *config.Config, key string) string {
	for _, a := range cfg.AttachedKeys() {
		for _, k := range a.Keys {
			if k == key {
				return a.Setting
			}
		}
	}
	return "unknown"
}
