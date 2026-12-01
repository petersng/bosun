package tui

// gather tracks one kind of background load: which row it is for, which
// attempt it is, and whether it is still running.
type gather struct {
	key      string // Task.Key() of the row the running load is for
	seq      int
	inFlight bool
}

// start records a load for key and returns its sequence number.
func (g *gather) start(key string) int {
	g.key, g.inFlight = key, true
	g.seq++
	return g.seq
}

// busy reports whether a load is running.
func (g gather) busy() bool { return g.inFlight }

// busyFor reports whether the load running now is key's own.
func (g gather) busyFor(key string) bool { return g.inFlight && g.key == key }

// accept reports whether a landed load is the latest one and marks it finished.
// An overtaken load leaves the in-flight flag set for the load that overtook it.
func (g *gather) accept(seq int) bool {
	if seq != g.seq {
		return false
	}
	g.inFlight = false
	return true
}
