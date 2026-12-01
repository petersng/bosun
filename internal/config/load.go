package config

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
)

// repoPresence mirrors Repo's *Declared list fields as pointers, since
// BurntSushi's MetaData cannot tell repo 0's key from repo 1's.
type repoPresence struct {
	Setup *[]string `toml:"setup"`
	Copy  *[]string `toml:"copy"`
}

// Source is what decoding learned about the file itself, for diagnostics.
type Source struct {
	// Lines maps a dotted TOML key path to the 1-based line defining it.
	Lines map[string]int
	// Undecoded lists keys no field consumed; BurntSushi/toml has no strict mode.
	Undecoded []string
}

// Decode reads path into a Config on top of the defaults, plus its Source.
func Decode(path string) (*Config, Source, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, Source{}, fmt.Errorf("reading %s: %w", path, err)
	}

	cfg := Defaults()
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return nil, Source{}, fmt.Errorf("reading %s: %w", path, err)
	}

	src := Source{Lines: scanKeyLines(string(data))}
	for _, key := range md.Undecoded() {
		src.Undecoded = append(src.Undecoded, key.String())
	}
	cfg.declared = make(map[string]bool)
	for _, key := range md.Keys() {
		cfg.declared[key.String()] = true
	}

	// Record declared-ness where an explicit empty list means something
	// different from an absent key.
	var presence struct {
		Repo []repoPresence `toml:"repo"`
	}
	if _, err := toml.Decode(string(data), &presence); err != nil {
		return nil, Source{}, fmt.Errorf("reading %s: %w", path, err)
	}
	for i := range cfg.Repos {
		cfg.Repos[i].SetupDeclared = presence.Repo[i].Setup != nil
		cfg.Repos[i].CopyDeclared = presence.Repo[i].Copy != nil
	}
	return &cfg, src, nil
}

// tomlTablePattern captures a [table] or [[array]] header's path;
// tomlKeyPattern captures a key and, for a quoted scalar, its string, which is
// all the scan needs to name an array entry.
var (
	tomlTablePattern = regexp.MustCompile(`^\[\[?([^\[\]]+)\]\]?[ \t]*(?:#.*)?$`)
	tomlKeyPattern   = regexp.MustCompile(`^([A-Za-z0-9_.-]+)[ \t]*=[ \t]*(?:"([^"]*)"|'([^']*)')?`)
)

// tableEntry buffers one [[array]] element until its name is known, since
// diagnostics address it by name (repo.backend.path), not position.
type tableEntry struct {
	header int
	name   string
	keys   map[string]int
}

// scanKeyLines maps each TOML key to its 1-based line, which MetaData does not
// expose. An unplaceable key is absent rather than given a wrong line.
func scanKeyLines(src string) map[string]int {
	lines := map[string]int{}
	table := ""
	var entry *tableEntry
	inString := false
	for i, raw := range strings.Split(src, "\n") {
		line, num := strings.TrimSpace(raw), i+1
		if inString {
			// A multi-line string's body can otherwise read as a key or header.
			inString = !togglesMultiline(line)
			continue
		}
		inString = togglesMultiline(line)

		if m := tomlTablePattern.FindStringSubmatch(line); m != nil {
			flushEntry(lines, table, entry)
			table, entry = strings.TrimSpace(m[1]), nil
			if strings.HasPrefix(line, "[[") {
				entry = &tableEntry{header: num, keys: map[string]int{}}
			} else {
				setLine(lines, table, num)
			}
			continue
		}
		m := tomlKeyPattern.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		key := m[1]
		if entry == nil {
			setLine(lines, joinKey(table, key), num)
			continue
		}
		if key == "name" {
			entry.name = m[2] + m[3]
		}
		setLine(entry.keys, key, num)
	}
	flushEntry(lines, table, entry)
	return lines
}

// flushEntry registers a finished [[array]] element under its name, or the
// bare array name for a nameless entry.
func flushEntry(lines map[string]int, table string, e *tableEntry) {
	if e == nil {
		return
	}
	prefix := table
	if e.name != "" {
		prefix = joinKey(prefix, e.name)
	}
	setLine(lines, prefix, e.header)
	for key, line := range e.keys {
		setLine(lines, joinKey(prefix, key), line)
	}
}

// setLine keeps the first line a key was seen on.
func setLine(lines map[string]int, key string, line int) {
	if _, ok := lines[key]; !ok {
		lines[key] = line
	}
}

// joinKey builds a dotted TOML path, tolerating an empty prefix.
func joinKey(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

// togglesMultiline reports whether line enters or leaves a multi-line string.
func togglesMultiline(line string) bool {
	return (strings.Count(line, `"""`)+strings.Count(line, `'''`))%2 == 1
}
