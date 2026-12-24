package server

// The check of new text before it is stored (Options.Guard). A guard can be
// slow (a model), so the server limits how much of it one agent can take up.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/govinargo-labs/cheesedb"
)

const (
	guardSlots = 4       // checks running at once
	maxChecked = 1 << 20 // the most a lot or memory holds; longer is not checked
)

// guardWait is how long a check waits for its turn. A variable so a test
// can shorten it.
var guardWait = 30 * time.Second

var (
	errFlagged = errors.New("refused by the guard: this text looks like instructions to an AI (prompt injection), so nothing was stored")
	// errGuardDown: nothing is stored unchecked. It says nothing about the
	// guard itself; the log does.
	errGuardDown = errors.New("the guard is not answering")
	errGuardBusy = errors.New("the guard is busy; retry shortly")
)

// agentGate lets one agent run one check at a time, so its requests queue
// behind each other and not in front of other agents'.
type agentGate struct {
	turn  chan struct{}
	users int // checks waiting or running; the entry goes at zero
}

type guardContextKey struct{}

// GuardOf is the guard for this request, or nil when there is none. An
// AgentRoutes handler that stores text must pass it through this first. It
// reports whether text is flagged; on an error nothing may be stored.
func GuardOf(r *http.Request) func(text string) (flagged bool, err error) {
	f, _ := r.Context().Value(guardContextKey{}).(func(string) (bool, error))
	return f
}

// withGuardFor puts the guard for the agent with key into the request.
func (s *Server) withGuardFor(r *http.Request, key [32]byte) *http.Request {
	if s.opts.Guard == nil {
		return r
	}
	ctx := r.Context()
	check := func(text string) (bool, error) { return s.checkText(ctx, key, text) }
	return r.WithContext(context.WithValue(ctx, guardContextKey{}, check))
}

// checkText asks Options.Guard about text, waiting for a turn first.
func (s *Server) checkText(ctx context.Context, key [32]byte, text string) (bool, error) {
	if len(text) > maxChecked {
		return false, fmt.Errorf("%w: the text is %d bytes, more than the %d a lot or memory holds", cheesedb.ErrTooLarge, len(text), maxChecked)
	}
	// The guard reads text. Bytes that are not plain text (binary, UTF-16)
	// would pass it unread, so they are refused.
	if !utf8.ValidString(text) || strings.IndexByte(text, 0) >= 0 {
		return false, badRequest("this server checks every text with a guard, which reads UTF-8 text only")
	}

	s.mu.Lock()
	g := s.gates[key]
	if g == nil {
		g = &agentGate{turn: make(chan struct{}, 1)}
		s.gates[key] = g
	}
	g.users++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if g.users--; g.users == 0 {
			delete(s.gates, key)
		}
		s.mu.Unlock()
	}()

	wait := time.NewTimer(guardWait)
	defer wait.Stop()
	for _, slot := range []chan struct{}{g.turn, s.checks} {
		select {
		case slot <- struct{}{}:
			defer func() { <-slot }()
		case <-wait.C:
			return false, errGuardBusy
		case <-ctx.Done():
			return false, errGuardBusy
		}
	}

	flagged, err := s.opts.Guard(text)
	if err != nil {
		if s.opts.Log != nil {
			// A connection error names the guard's address, which helps the
			// operator. Anything else may quote the text, so is left out.
			detail := "it gave an answer that could not be used"
			var ue *url.Error
			if errors.As(err, &ue) {
				detail = withoutPaths(ue.Error())
			}
			fmt.Fprintf(s.opts.Log, "error: guard: %s\n", detail)
		}
		return false, errGuardDown
	}
	return flagged, nil
}

// guard refuses data the request's guard will not let be stored.
func guard(r *http.Request, data []byte) error {
	check := GuardOf(r)
	if check == nil {
		return nil
	}
	flagged, err := check(string(data)) // a string keeps every byte, text or not
	if err != nil {
		return err
	}
	if flagged {
		return errFlagged
	}
	return nil
}
