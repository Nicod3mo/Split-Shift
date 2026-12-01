package web

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Nicod3mo/Split-Shift/app/internal/ui"
)

// session is one browser tab's replay. mu serialises its actions.
type session struct {
	id    string
	mu    sync.Mutex
	model *ui.Model

	lastUsed time.Time // guarded by store.mu
}

// apply runs one message through the model the way the Bubble Tea runtime
// would: Update, then every returned command, synchronously and bounded.
func (s *session) apply(msg tea.Msg) {
	drive(s.model, []tea.Msg{msg})
}

const maxDriveSteps = 16

func drive(m tea.Model, queue []tea.Msg) {
	for steps := 0; len(queue) > 0 && steps < maxDriveSteps; steps++ {
		msg := queue[0]
		queue = queue[1:]
		_, cmd := m.Update(msg)
		queue = append(queue, runCmd(cmd, 0)...)
	}
}

// runCmd executes a command and returns the messages it produced. Quitting
// is ignored: a browser session never ends the server's program.
func runCmd(cmd tea.Cmd, depth int) []tea.Msg {
	if cmd == nil || depth > 4 {
		return nil
	}
	switch msg := cmd().(type) {
	case nil, tea.QuitMsg:
		return nil
	case tea.BatchMsg:
		var out []tea.Msg
		for _, c := range msg {
			out = append(out, runCmd(c, depth+1)...)
		}
		return out
	default:
		return []tea.Msg{msg}
	}
}

// store keeps sessions in memory with an idle TTL and a size cap; when full,
// the least recently used session is evicted.
type store struct {
	mu   sync.Mutex
	m    map[string]*session
	ttl  time.Duration
	max  int
	now  func() time.Time
	gone int // sessions expired or evicted, for logs and tests
}

func newStore(ttl time.Duration, max int, now func() time.Time) *store {
	return &store{m: map[string]*session{}, ttl: ttl, max: max, now: now}
}

func (st *store) add(s *session) {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	st.sweepLocked(now)
	for len(st.m) >= st.max {
		var oldest *session
		for _, c := range st.m {
			if oldest == nil || c.lastUsed.Before(oldest.lastUsed) {
				oldest = c
			}
		}
		delete(st.m, oldest.id)
		st.gone++
	}
	s.lastUsed = now
	st.m[s.id] = s
}

// get returns a live session and marks it used.
func (st *store) get(id string) (*session, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	s, ok := st.m[id]
	if !ok {
		return nil, false
	}
	now := st.now()
	if now.Sub(s.lastUsed) > st.ttl {
		delete(st.m, id)
		st.gone++
		return nil, false
	}
	s.lastUsed = now
	return s, true
}

// sweep drops expired sessions and reports how many it dropped.
func (st *store) sweep() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.sweepLocked(st.now())
}

func (st *store) sweepLocked(now time.Time) int {
	n := 0
	for id, s := range st.m {
		if now.Sub(s.lastUsed) > st.ttl {
			delete(st.m, id)
			n++
		}
	}
	st.gone += n
	return n
}

func (st *store) len() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.m)
}

// newID returns a random 128-bit session id in lowercase hex.
func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails
	return hex.EncodeToString(b[:])
}

// validID reports whether id looks like a session id.
func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
