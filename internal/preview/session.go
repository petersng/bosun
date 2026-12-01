package preview

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// State is where a Stream's bytes come from, and so how fresh its frames are.
type State string

const (
	Live  State = "live"  // piped from a running pane
	Stale State = "stale" // the pipe died; the last frame is frozen
	Final State = "final" // a dead pane's preserved screen, captured once
	Setup State = "setup" // tailing a setup log, not a pane at all
)

// defaultMaxFPS applies when Source.MaxFPS is zero, matching config's preview_max_fps default.
var defaultMaxFPS = config.Defaults().PreviewMaxFPS

// defaultLogCols and defaultLogRows size a setup log's emulator, which has no pane
// geometry; the dashboard crops or pads the result.
const defaultLogCols, defaultLogRows = 80, 24

// feedPollInterval is how often a tailed log, or a pipe awaiting its relay, is re-checked.
const feedPollInterval = 20 * time.Millisecond

// defaultRelayTimeout bounds the wait for a relay to attach before going Stale, so
// a relay that never connects cannot keep claiming Live.
const defaultRelayTimeout = 5 * time.Second

// ErrRelayNotAttached is a Stale stream's Err when the relay never connected in time.
var ErrRelayNotAttached = errors.New("preview: the pipe relay never connected")

// ErrPipeClosed is a Stale stream's Err when the relay connected then went away, as
// when a pane or session ends.
var ErrPipeClosed = errors.New("preview: the pane's output pipe closed")

// stopPipeTimeout bounds Close's StopPipe call so a hung tmux cannot hang Close.
const stopPipeTimeout = 5 * time.Second

// Source opens preview streams against one tmux server. Relay is the argv pipe-pane
// runs to carry a pane's output into a Stream, with the fifo path appended.
type Source struct {
	Tmux   tmux.Client
	MaxFPS int
	Relay  []string

	// relayTimeout overrides defaultRelayTimeout so tests need not wait the full bound.
	relayTimeout time.Duration
}

// Stream feeds a live pane, a dead pane's screen, or a setup log into an Emulator,
// coalescing frames onto a channel for a consumer that is not always reading.
type Stream struct {
	emulator     *Emulator
	frames       chan Frame
	maxFPS       int
	relayTimeout time.Duration // how long feedPipe waits for a relay to attach
	dirty        int32         // set after each emulator Write, cleared by pump; atomic

	stateMu sync.Mutex
	state   State
	err     error // why state became Stale; nil otherwise

	stopCh    chan struct{}
	pumpDone  chan struct{}
	closeOnce sync.Once

	// tmux and target are set only for Open's live streams, whose pipe Close stops.
	tmux   tmux.Client
	target string

	// fifo, chunks and feedDone are set by feed for a fifo-fed stream.
	fifo     *fifo
	chunks   chan []byte
	feedDone chan struct{}
}

// Open starts a live stream for a pane: pipe into a buffer, capture the screen, then
// replay the buffer on top, since pipe-pane only delivers output written after it starts.
func (s Source) Open(ctx context.Context, target string, w, h int) (*Stream, error) {
	_, dead, err := s.Tmux.PaneStatus(ctx, target)
	if err != nil {
		return nil, err
	}
	if dead {
		// pipe-pane fails on a dead pane with "target pane has exited".
		return s.OpenDead(ctx, target)
	}

	if len(s.Relay) == 0 {
		return nil, errors.New("preview: Source.Relay is not set")
	}
	fx, err := newFIFO()
	if err != nil {
		return nil, err
	}
	// No -o: on an already-piped pane it would close the pipe and leave none.
	if err := s.Tmux.PipePane(ctx, target, relayCommand(s.Relay, fx.path)); err != nil {
		_ = fx.close()
		return nil, err
	}

	seed, err := s.Tmux.Capture(ctx, target, true) // -e for colors, no -J
	var cx, cy int
	var alt bool
	if err == nil {
		cx, cy, alt, err = s.Tmux.PaneCursor(ctx, target)
	}
	if err != nil {
		_ = s.Tmux.StopPipe(ctx, target)
		_ = fx.close()
		return nil, err
	}

	em := NewEmulator(w, h)
	seedEmulator(em, seed, cx, cy, alt)
	// Output written during the capture is on both the screen and in the fifo, so it may
	// show twice; duplication beats loss.
	_, _ = em.Write(fx.readAvailable())

	st := newStream(em, s.MaxFPS)
	st.tmux, st.target = s.Tmux, target
	if s.relayTimeout > 0 {
		st.relayTimeout = s.relayTimeout
	}

	go st.pump()
	st.feed(fx)
	return st, nil
}

// OpenDead captures a dead pane's preserved screen once, since pipe-pane fails on an
// exited pane. Its one frame is final.
func (s Source) OpenDead(ctx context.Context, target string) (*Stream, error) {
	seed, err := s.Tmux.Capture(ctx, target, true)
	if err != nil {
		return nil, err
	}
	w, err := s.Tmux.PaneWidth(ctx, target)
	if err != nil {
		return nil, err
	}

	em := NewEmulator(w, len(seed))
	_, _ = em.Write([]byte(strings.Join(seed, "\r\n")))

	st := newStream(em, s.MaxFPS)
	st.setState(Final)
	go st.pump()
	return st, nil
}

// OpenLog tails a setup log; see feedLog. The file need not exist yet.
func (s Source) OpenLog(ctx context.Context, path string) (*Stream, error) {
	em := NewEmulator(defaultLogCols, defaultLogRows)

	st := newStream(em, s.MaxFPS)
	st.setState(Setup)

	go st.pump()
	go st.feedLog(path)
	return st, nil
}

// Frames is the channel of rendered frames, closed once Close finishes.
func (st *Stream) Frames() <-chan Frame { return st.frames }

// Scrollback exposes the emulator's bounded scrollback window. See Emulator.Scrollback.
func (st *Stream) Scrollback(offset, height int) []string {
	return st.emulator.Scrollback(offset, height)
}

// ScrollbackLen reports how much scrollback sits above the screen. See Emulator.ScrollbackLen.
func (st *Stream) ScrollbackLen() int { return st.emulator.ScrollbackLen() }

// State reports where this stream's bytes are currently coming from.
func (st *Stream) State() State {
	st.stateMu.Lock()
	defer st.stateMu.Unlock()
	return st.state
}

// Err reports why the stream went Stale, or nil while it has not.
func (st *Stream) Err() error {
	st.stateMu.Lock()
	defer st.stateMu.Unlock()
	return st.err
}

func (st *Stream) setState(s State) {
	st.stateMu.Lock()
	st.state = s
	st.stateMu.Unlock()
}

// fail marks the stream Stale for reason unless Close has begun, then marks it dirty
// so pump re-emits the screen.
func (st *Stream) fail(reason error) {
	if st.closing() {
		return
	}
	st.stateMu.Lock()
	st.state, st.err = Stale, reason
	st.stateMu.Unlock()
	st.markDirty()
}

// Close tears the stream down and is safe to repeat. It waits for pump and feedPipe,
// never for writeLoop or feedLog, which may be stuck in a slow Write. Unless another
// viewer displaced our pipe (ErrPipeClosed), Close stops it.
func (st *Stream) Close() error {
	var err error
	st.closeOnce.Do(func() {
		close(st.stopCh)
		if st.fifo != nil {
			st.fifo.interrupt()
		}
		<-st.pumpDone

		if st.target != "" && !errors.Is(st.Err(), ErrPipeClosed) {
			ctx, cancel := context.WithTimeout(context.Background(), stopPipeTimeout)
			defer cancel()
			err = st.tmux.StopPipe(ctx, st.target)
		}
		if st.feedDone != nil {
			<-st.feedDone
		}
		_ = st.emulator.Close()
		if st.fifo != nil {
			if ferr := st.fifo.close(); err == nil {
				err = ferr
			}
		}
	})
	return err
}

// newStream builds a Live Stream ready for pump and a feeder; OpenDead and OpenLog
// override State before starting their own.
func newStream(em *Emulator, maxFPS int) *Stream {
	if maxFPS <= 0 {
		maxFPS = defaultMaxFPS
	}
	return &Stream{
		emulator:     em,
		frames:       make(chan Frame, 1),
		maxFPS:       maxFPS,
		state:        Live,
		stopCh:       make(chan struct{}),
		pumpDone:     make(chan struct{}),
		relayTimeout: defaultRelayTimeout,
	}
}

// pump owns the frames channel: it emits the seeded frame at once, then a coalesced
// frame at most maxFPS times a second. A stale frame is never sent for a change; the
// stream stays dirty, so a busy writer delays a frame but never freezes one.
func (st *Stream) pump() {
	defer func() {
		close(st.frames)
		close(st.pumpDone)
	}()

	f, fresh := st.emulator.awaitFrame(st.stopCh)
	if !fresh {
		st.markDirty()
	}
	var sent sentFrame
	sent.emit(st, f)

	ticker := time.NewTicker(time.Second / time.Duration(st.maxFPS))
	defer ticker.Stop()
	for {
		select {
		case <-st.stopCh:
			return
		case <-ticker.C:
			if atomic.SwapInt32(&st.dirty, 0) == 0 {
				continue
			}
			f, fresh := st.emulator.awaitFrame(st.stopCh)
			if !fresh {
				// A State change still goes out on the cached frame.
				if st.State() != sent.state {
					sent.emit(st, f)
				}
				st.markDirty()
				continue
			}
			sent.emit(st, f)
		}
	}
}

// sentFrame is the last frame pump sent and the State it was sent under.
type sentFrame struct {
	frame Frame
	state State
	ok    bool
}

// emit sends f unless it repeats the last frame sent under the same State. A State
// change alone still sends, since consumers read State only when a frame arrives.
func (s *sentFrame) emit(st *Stream, f Frame) {
	state := st.State()
	if s.ok && s.state == state && sameFrame(s.frame, f) {
		return
	}
	*s = sentFrame{frame: f, state: state, ok: true}
	st.emit(f)
}

// sameFrame reports whether two frames would render identically.
func sameFrame(a, b Frame) bool {
	return a.CursorRow == b.CursorRow && a.CursorCol == b.CursorCol &&
		a.Width == b.Width && a.Height == b.Height && slices.Equal(a.Lines, b.Lines)
}

// emit replaces any unconsumed pending frame rather than queuing. frames has capacity
// 1 and pump is its only sender, so drain then resend cannot race.
func (st *Stream) emit(f Frame) {
	select {
	case st.frames <- f:
		return
	default:
	}
	select {
	case <-st.frames:
	default:
	}
	select {
	case st.frames <- f:
	default:
	}
}

func (st *Stream) markDirty() { atomic.StoreInt32(&st.dirty, 1) }

// feed starts a fifo-fed stream's goroutines: feedPipe drains the fifo and writeLoop
// applies it, so the goroutine Close waits for is never stuck in a Write.
func (st *Stream) feed(fx *fifo) {
	st.fifo = fx
	st.chunks = make(chan []byte)
	st.feedDone = make(chan struct{})
	go st.feedPipe()
	go st.writeLoop()
}

// feedPipe hands fifo chunks to writeLoop until Close or a real disconnect. EAGAIN
// means a writer is attached, telling "no writer yet" from "writer gone".
func (st *Stream) feedPipe() {
	defer close(st.feedDone)
	buf := make([]byte, pipeReadSize)
	connected := false
	attachBy := time.Now().Add(st.relayTimeout)
	for {
		var n int
		var err error
		if connected {
			n, err = st.fifo.read(buf)
		} else {
			n, err = st.fifo.readNow(buf)
		}

		switch {
		case err == nil:
			connected = true
			select {
			case st.chunks <- bytes.Clone(buf[:n]):
			case <-st.stopCh:
				return
			}
		case errors.Is(err, errNoData):
			connected = true
			if !st.pause(feedPollInterval) {
				return
			}
		case errors.Is(err, io.EOF) && !connected:
			if time.Now().After(attachBy) {
				st.fail(ErrRelayNotAttached)
				return
			}
			if !st.pause(feedPollInterval) {
				return
			}
		case errors.Is(err, io.EOF):
			st.fail(ErrPipeClosed)
			return
		default:
			// Close's deadline cutting the read short lands here too; fail ignores it then.
			st.fail(fmt.Errorf("preview: reading the pipe: %w", err))
			return
		}
	}
}

// writeLoop is the only goroutine writing a live pane's bytes into the emulator.
// Nothing waits for it; see Close.
func (st *Stream) writeLoop() {
	for {
		select {
		case <-st.stopCh:
			return
		case chunk := <-st.chunks:
			if !st.write(chunk) {
				return // emulator already closed
			}
		}
	}
}

// pipeReadSize is the buffer each read of a pane's output pipe fills.
const pipeReadSize = 64 * 1024

// writeChunk caps one emulator Write, so a frame reader waits behind one chunk at most.
const writeChunk = 4 * 1024

// write feeds p in writeChunk pieces, marking the stream dirty after each so pump shows
// progress, and reports false once the emulator is closed.
func (st *Stream) write(p []byte) bool {
	for len(p) > 0 {
		n := min(len(p), writeChunk)
		if _, err := st.emulator.Write(p[:n]); err != nil {
			return false
		}
		st.markDirty()
		p = p[n:]
	}
	return true
}

// pause waits d, reporting false instead as soon as Close begins.
func (st *Stream) pause(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-st.stopCh:
		return false
	case <-t.C:
		return true
	}
}

// closing reports whether Close has begun.
func (st *Stream) closing() bool {
	select {
	case <-st.stopCh:
		return true
	default:
		return false
	}
}

// ansiFullReset clears the emulator before replaying a setup log from the top.
const ansiFullReset = "\x1bc"

// feedLog tails path by polling, showing each change through logTail.
func (st *Stream) feedLog(path string) {
	tail := logTail{path: path}
	for {
		if out, reset, ok := tail.next(); ok && !st.showLog(out, reset) {
			return
		}
		if !st.pause(feedPollInterval) {
			return
		}
	}
}

// logCheckBytes is how much of the last shown tail is reread to prove the file still
// holds it before reading new bytes as an append.
const logCheckBytes = 4 * 1024

// logTail follows a setup log, reading only appended bytes. It rereads from the top
// when the file was replaced, shrank, or changed under the last bytes shown, as a
// rerun that truncates and outgrows the log does.
type logTail struct {
	path   string
	seen   os.FileInfo // the file as last read; nil before the first read
	offset int64       // bytes shown so far
	shown  []byte      // the last up to logCheckBytes bytes shown, ending at offset
}

// next returns the bytes changed since the last call and whether the screen must reset
// first. ok is false when nothing changed or the read failed, so a later call retries.
func (t *logTail) next() (out []byte, reset, ok bool) {
	if info, err := os.Stat(t.path); err != nil || (t.seen != nil && !logChanged(t.seen, info)) {
		return nil, false, false
	}
	f, err := os.Open(t.path)
	if err != nil {
		return nil, false, false
	}
	defer f.Close() //nolint:errcheck // read only
	info, err := f.Stat()
	if err != nil {
		return nil, false, false
	}

	appended := t.seen != nil && os.SameFile(t.seen, info) && info.Size() >= t.offset
	from := int64(0)
	if appended {
		from = t.offset - int64(len(t.shown))
	}
	data, err := readFrom(f, from)
	if err == nil && appended && !bytes.HasPrefix(data, t.shown) {
		appended, from = false, 0
		data, err = readFrom(f, 0)
	}
	if err != nil {
		return nil, false, false
	}

	if appended {
		out = data[len(t.shown):]
	} else {
		out, reset = data, t.offset > 0
	}
	t.seen, t.offset = info, from+int64(len(data))
	t.shown = bytes.Clone(data[max(len(data)-logCheckBytes, 0):])
	return out, reset, true
}

// readFrom reads f from offset to its end.
func readFrom(f *os.File, offset int64) ([]byte, error) {
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

// logChanged reports whether a setup log may have changed between two stats.
func logChanged(before, after os.FileInfo) bool {
	return !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime())
}

// showLog writes out into the emulator, after a reset when the log was rewritten,
// and reports false once the emulator is closed.
func (st *Stream) showLog(out []byte, reset bool) bool {
	if reset {
		out = append([]byte(ansiFullReset), out...)
	}
	if len(out) == 0 {
		return true
	}
	// A setup log is redirected output, not a pty transcript, so a bare "\n" would
	// staircase lines; an extra "\r" fixes that.
	return st.write(bytes.ReplaceAll(out, []byte("\n"), []byte("\r\n")))
}

const (
	ansiEnterAltScreen    = "\x1b[?1049h"
	ansiHome              = "\x1b[H"
	ansiResetSGR          = "\x1b[0m"
	ansiResetHyperlink    = "\x1b]8;;\x1b\\"
	ansiCursorPositionFmt = "\x1b[%d;%dH"
)

// seedEmulator writes a captured screen into a fresh emulator, entering the alternate
// screen when the pane has one and placing the cursor where tmux reports it.
func seedEmulator(em *Emulator, seed []string, cursorX, cursorY int, altScreen bool) {
	var b strings.Builder
	if altScreen {
		b.WriteString(ansiEnterAltScreen)
	}
	b.WriteString(ansiHome)
	b.WriteString(strings.Join(seed, "\r\n"))
	b.WriteString(ansiResetSGR)
	fmt.Fprintf(&b, ansiCursorPositionFmt, cursorY+1, cursorX+1)
	_, _ = em.Write([]byte(b.String()))
}

// errNoData is a fifo read finding no data with a writer attached, unlike io.EOF;
// see feedPipe.
var errNoData = errors.New("preview: fifo has no data right now")

// fifo is a named pipe under os.TempDir carrying a pane's output into a Stream. Its
// read end is an *os.File: close-on-exec, deadline-capable, safe from fd reuse. Its
// name carries the owning pid so strays can be swept.
type fifo struct {
	path string
	file *os.File
	raw  syscall.RawConn
}

// fifoPrefix begins every fifo name this package creates, so strays can be swept.
const fifoPrefix = "bosun-preview-"

// fifoAttempts bounds newFIFO's tries; with 128 random bits a collision is deliberate
// or impossible.
const fifoAttempts = 3

// newFIFO creates a named pipe under os.TempDir and opens its read end non-blocking,
// so the open never waits for the relay.
func newFIFO() (*fifo, error) { return newFIFOIn(os.TempDir(), fifoName) }

// newFIFOIn is newFIFO over an explicit directory and name source. An occupied path
// is retried under a fresh name, so a pre-created path cannot deny previews.
func newFIFOIn(dir string, name func() string) (*fifo, error) {
	sweepOnce(dir)
	var err error
	for i := 0; i < fifoAttempts; i++ {
		fx, ferr := makeFIFO(filepath.Join(dir, name()))
		if !errors.Is(ferr, os.ErrExist) {
			return fx, ferr
		}
		err = ferr
	}
	return nil, err
}

// fifoName holds this pid, for removeStaleFIFOs, and enough randomness that the path
// cannot be guessed and occupied ahead of time.
func fifoName() string {
	return fmt.Sprintf("%s%d-%s.fifo", fifoPrefix, os.Getpid(), rand.Text())
}

// makeFIFO creates the pipe at path and opens its read end. Mode 0600 keeps the
// agent's screen from other users in the world-writable temp directory.
func makeFIFO(path string) (*fifo, error) {
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		return nil, fmt.Errorf("preview: creating fifo: %w", err)
	}
	file, err := openFIFORead(path)
	if err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("preview: opening fifo: %w", err)
	}
	raw, err := file.SyscallConn()
	if err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("preview: opening fifo: %w", err)
	}
	return &fifo{path: path, file: file, raw: raw}, nil
}

// openFIFORead opens path's read end without waiting for a writer. O_NOFOLLOW refuses
// a symlink swapped in after Mkfifo.
func openFIFORead(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
}

// swept records the directories removeStaleFIFOs has already walked.
var (
	sweptMu sync.Mutex
	swept   = map[string]bool{}
)

// sweepOnce removes dir's strays the first time it is asked; only a killed bosun leaves
// one, and the next start collects any late stray.
func sweepOnce(dir string) {
	sweptMu.Lock()
	defer sweptMu.Unlock()
	if swept[dir] {
		return
	}
	swept[dir] = true
	removeStaleFIFOs(dir)
}

// removeStaleFIFOs deletes preview fifos in dir whose creating process is gone,
// which only a killed bosun leaves.
func removeStaleFIFOs(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if staleFIFO(e) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// staleFIFO reports whether e is this user's preview fifo whose creator has exited.
// Info comes from the walk's lstat, so a symlink is never followed.
func staleFIFO(e os.DirEntry) bool {
	pid, ok := fifoOwner(e.Name())
	if !ok {
		return false
	}
	info, err := e.Info()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return false
	}
	return !xexec.ProcessAlive(pid)
}

// fifoOwner reads the pid in a preview fifo's name, false for a foreign name.
func fifoOwner(name string) (int, bool) {
	rest, ok := strings.CutPrefix(name, fifoPrefix)
	if !ok {
		return 0, false
	}
	rest, ok = strings.CutSuffix(rest, ".fifo")
	if !ok {
		return 0, false
	}
	digits, _, ok := strings.Cut(rest, "-")
	if !ok {
		return 0, false
	}
	pid, err := strconv.Atoi(digits)
	if err != nil || pid < 1 {
		return 0, false
	}
	return pid, true
}

// readNow makes one non-waiting read: errNoData when a writer is attached but silent,
// io.EOF when none is attached.
func (f *fifo) readNow(p []byte) (int, error) {
	var n int
	var errno error
	if err := f.raw.Read(func(fd uintptr) bool {
		n, errno = syscall.Read(int(fd), p)
		return true
	}); err != nil {
		return 0, err
	}
	switch {
	case errno == syscall.EAGAIN:
		return 0, errNoData
	case errno != nil:
		return 0, errno
	case n == 0:
		return 0, io.EOF
	}
	return n, nil
}

// read waits in the runtime poller until the fifo has data or its writer goes. Where
// the poller cannot watch a fifo, it reports errNoData like readNow.
func (f *fifo) read(p []byte) (int, error) {
	n, err := f.file.Read(p)
	if errors.Is(err, syscall.EAGAIN) {
		return 0, errNoData
	}
	return n, err
}

// interrupt makes a waiting read, and every later one, return at once.
func (f *fifo) interrupt() {
	_ = f.file.SetReadDeadline(time.Now())
}

// readAvailable drains whatever has arrived since the pipe started, for Open's seed step.
func (f *fifo) readAvailable() []byte {
	var out []byte
	buf := make([]byte, pipeReadSize)
	for {
		n, err := f.readNow(buf)
		if err != nil {
			return out
		}
		out = append(out, buf[:n]...)
	}
}

func (f *fifo) close() error {
	err := f.file.Close()
	if rmErr := os.Remove(f.path); rmErr != nil && !os.IsNotExist(rmErr) && err == nil {
		err = rmErr
	}
	return err
}
