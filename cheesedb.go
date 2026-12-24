// Package cheesedb is agent memory with a recall button: an append-only,
// hash-chained ledger where every memory records the sources it was learned
// from, and recalling a source removes what depended on it.
//
// One folder holds many agents; each agent is reachable only through its
// own token.
//
//	s, _ := cheesedb.Open("/data/cheesedb")  // once, at startup
//	tok, _ := s.CreateAgent("alice")         // once; keep the token
//	alice, _ := s.OpenAgent(tok)             // whenever Alice needs her memory
//	defer alice.Close()
//
// Isolation is by token, not by name. No method on an Agent takes an agent
// name or id, so code holding Alice's handle (a tool, a prompt-injected
// agent) has no parameter it could change to reach Bob. The only route to
// Bob is Bob's token.
//
// On disk:
//
//	<dir>/
//	  LOCK                 held while a Store is open: one Store per folder
//	  616c696365/          hex of the agent's name ("alice"), 0700
//	    agent.key          SHA-256 of the token, never the token itself
//	    000001.seg ...     the agent's log (internal/logfile)
//	    000001.seal ...
//	    state.snap         a snapshot of the agent's state, so opening replays
//	                       only newer records; only once the log has 1,000
//	                       records (internal/ledger/snapshot.go)
//	    index-64656661756c74/   a vector index ("default"), only if created
//	      index.meta       dims and label
//	      000001.seg ...   its own log of vectors
//
// See ARCHITECTURE.md section 3 and THREAT_MODEL.md.
package cheesedb

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/govinargo-labs/cheesedb/internal/ledger"
	"github.com/govinargo-labs/cheesedb/internal/logfile"
	"github.com/govinargo-labs/cheesedb/internal/private"
	"github.com/govinargo-labs/cheesedb/internal/record"
)

// The types callers use, named here so they never need an internal package.
type (
	ID        = ledger.ID
	Leg       = ledger.Leg
	Mode      = ledger.Mode
	Reason    = ledger.Reason
	Item      = ledger.Item
	Trace     = ledger.Trace
	TraceNode = ledger.TraceNode
	Kind      = record.Type
	Report    = logfile.Report
	Hit       = ledger.Hit
	Typical   = ledger.Typical
	Embedding = ledger.Embedding
	IndexInfo = ledger.IndexInfo
	ScopeKind = ledger.ScopeKind
	ScopeInfo = ledger.ScopeInfo
	Role      = ledger.Role
	Rewrite   = ledger.Rewrite
)

const (
	Fair       = ledger.Fair
	Strict     = ledger.Strict
	Untrusted  = ledger.Untrusted
	Erase      = ledger.Erase
	Expired    = ledger.Expired
	Outdated   = ledger.Outdated // hides a memory a newer one replaces; see RecallWith
	KindLot    = record.TypeLot
	KindMemory = record.TypeMemory

	// Roles of a memory (Item.Role).
	RoleMemory  = ledger.RoleMemory  // knowledge learned through its legs
	RoleSummary = ledger.RoleSummary // written by Summarize

	// MaxDims caps the values per vector in an index.
	MaxDims = ledger.MaxDims

	// Scope kinds, for CreateScope (see Agent.Scope).
	ScopePlain  = ledger.Plain  // links freely with other plain scopes
	ScopeTenant = ledger.Tenant // nothing outside it may depend on what is inside it
	ScopeShared = ledger.Shared // anyone may depend on it; it depends only on shared scopes
)

var (
	ErrUnknownID   = ledger.ErrUnknownID
	ErrDeadParent  = ledger.ErrDeadParent
	ErrBadLegs     = ledger.ErrBadLegs
	ErrBadArgument = ledger.ErrBadArgument
	ErrCorrupt     = logfile.ErrCorrupt
	ErrNoIndex     = ledger.ErrNoIndex
	ErrIndexExists = ledger.ErrIndexExists
	ErrBadVector   = ledger.ErrBadVector
	ErrRecalled    = ledger.ErrRecalled
	ErrScopeLink   = ledger.ErrScopeLink
	ErrScopeExists = ledger.ErrScopeExists
	ErrClock       = ledger.ErrClock
	// ErrChanged means RecallWith removed nothing: the recall would now
	// remove something other than RecallOptions.Expect.
	ErrChanged = ledger.ErrChanged

	// ErrNeedRoot means the call changes the whole agent (Compact, indexes,
	// scopes), so a handle limited to a scope may not make it.
	ErrNeedRoot = errors.New("cheesedb: needs a handle on the whole agent, not one limited to a scope")

	// ErrBroken means a write to this agent's log failed (a full disk, an
	// I/O error). The agent refuses further writes until it is opened
	// again: retrying an fsync that failed cannot be trusted.
	ErrBroken = logfile.ErrBroken
	// ErrTooLarge means a lot or memory is over the 1 MiB record limit.
	ErrTooLarge = record.ErrTooLarge

	ErrBadName     = errors.New("cheesedb: agent name must be 1-127 bytes")
	ErrAgentExists = errors.New("cheesedb: an agent with this name already exists")
	ErrBadToken    = errors.New("cheesedb: no agent has this token")
	ErrAgentInUse  = errors.New("cheesedb: agent is open; close every handle first")
	ErrClosed      = errors.New("cheesedb: closed")
	ErrLocked      = errors.New("cheesedb: already open, in another process or by another Open in this one")
)

// MaxNameBytes caps an agent name. Its folder name is the hex of the name,
// twice as long, and most file systems allow 255 bytes per name.
const MaxNameBytes = 127

// Token is an agent's secret: 32 random bytes, returned once by
// CreateAgent. The store keeps only its SHA-256, so the files alone cannot
// open an agent.
type Token [32]byte

// String returns the token as 64 hex characters, for keeping it in a
// config file or secret store.
func (t Token) String() string { return hex.EncodeToString(t[:]) }

// ParseToken reads a token written by String.
func ParseToken(s string) (Token, error) {
	var t Token
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(t) {
		return Token{}, ErrBadToken
	}
	copy(t[:], b)
	return t, nil
}

// keyOf is what the store keeps instead of the token.
func keyOf(t Token) [32]byte { return sha256.Sum256(t[:]) }

// Store is one folder of agents.
type Store struct {
	dir  string
	lock *os.File // the open LOCK file; closing it releases the lock

	// mu guards the maps: which agents exist, and which are open. It is
	// held to create, open, close or delete an agent, never during an
	// agent's reads and writes or its replay, so agents never wait for
	// each other's work.
	mu      sync.Mutex
	agents  map[[32]byte]string  // token key -> agent folder name
	opening map[[32]byte]*shared // agents whose log is being replayed (see OpenAgent)
	open    map[[32]byte]*shared // agents open right now
	closing map[[32]byte]*shared // agents whose ledger is closing (see Agent.Close)
	closed  bool

	closeDone chan struct{} // closed when the first Close has finished

	// shut mirrors closed for handles, which check it on every call
	// without taking mu (that would make agents wait for each other).
	shut atomic.Bool
}

// shared is one open ledger, used by every handle opened with its token.
// Opening an agent twice gives two handles on ONE ledger, so there is
// never a second writer on the same files.
type shared struct {
	led     *ledger.Ledger
	report  Report
	handles int
	ready   chan struct{} // closed once the replay has finished, well or not
	err     error         // the replay's error, set before ready is closed
	done    chan struct{} // closed once led is closed
}

const (
	keyFile    = "agent.key"
	keyVersion = 1
	keySize    = 1 + 32 + 4 // version, SHA-256 of the token, CRC-32C
	tmpPrefix  = ".tmp-"    // folders being created or deleted
	lockName   = "LOCK"
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// openLedger replays an agent's log. A variable so tests can play a slow
// replay.
var openLedger = ledger.Open

// replayWait is called when an OpenAgent starts waiting for another call's
// replay of the same agent. Tests replace it to know a waiter is there.
var replayWait = func() {}

// Open opens (or creates) the store in dir. dir's parent must exist.
// The folder is created readable only by this OS user (0700).
//
// Only one Store may have a folder open at a time: a second Open, from
// another process or this one, fails with ErrLocked until Close. Two
// writers on the same files would corrupt them.
func Open(dir string) (*Store, error) {
	dir = filepath.Clean(dir)
	if err := private.Mkdir(dir); err == nil {
		if err := syncDir(filepath.Dir(dir)); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return nil, err
	}

	// Lock before anything else: load deletes leftover .tmp- folders,
	// which, without the lock, could be a create still running in another
	// process.
	lock, err := lockFile(filepath.Join(dir, lockName))
	if err != nil {
		return nil, err
	}
	s := &Store{dir: dir, lock: lock, agents: map[[32]byte]string{}, opening: map[[32]byte]*shared{}, open: map[[32]byte]*shared{}, closing: map[[32]byte]*shared{}, closeDone: make(chan struct{})}
	if err := s.load(); err != nil {
		lock.Close()
		return nil, err
	}
	return s, nil
}

// load finds the agents in the folder and cleans up interrupted creates
// and deletes.
func (s *Store) load() error {
	dir := s.dir
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		// A leftover temporary folder is a create or delete that a crash
		// interrupted. A create returns its token only after the rename,
		// so nobody holds a token for it; a delete had already been asked
		// for. Either way it can go.
		if strings.HasPrefix(name, tmpPrefix) {
			if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
				return err
			}
			continue
		}
		if !e.IsDir() || !isAgentFolder(name) {
			continue // not ours (LOCK, .DS_Store)
		}
		key, err := readKey(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if other, dup := s.agents[key]; dup {
			return fmt.Errorf("%w: agents %s and %s have the same key", ErrCorrupt, other, name)
		}
		s.agents[key] = name
	}
	return nil
}

// isAgentFolder reports whether name could be the hex of a valid agent name.
func isAgentFolder(name string) bool {
	b, err := hex.DecodeString(name)
	return err == nil && len(b) >= 1 && len(b) <= MaxNameBytes && hex.EncodeToString(b) == name
}

// CreateAgent creates an agent and returns its token. The token is shown
// only this once: the store keeps just its hash, so a lost token cannot be
// recovered (delete the agent instead).
//
// Names are compared byte by byte (1-127 bytes, any bytes). "A" and "a" are
// different agents, and so are two names that look identical but are
// encoded differently in Unicode.
func (s *Store) CreateAgent(name string) (Token, error) {
	if len(name) == 0 || len(name) > MaxNameBytes {
		return Token{}, ErrBadName
	}
	// Hex uses only 0-9 and a-f, so no name can contain "/" or ".." on
	// disk, and distinct names stay distinct even on case-insensitive file
	// systems (macOS): "A" is "41", "a" is "61".
	folder := hex.EncodeToString([]byte(name))

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Token{}, ErrClosed
	}
	final := filepath.Join(s.dir, folder)
	if _, err := os.Lstat(final); err == nil {
		return Token{}, ErrAgentExists
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Token{}, err
	}

	var tok Token
	if _, err := rand.Read(tok[:]); err != nil {
		return Token{}, err
	}
	key := keyOf(tok)

	// Build the agent under a temporary name, then rename it into place.
	// A rename is atomic, so a crash leaves either no agent or a complete
	// one, never a folder without its key.
	tmp, err := s.tmpPath()
	if err != nil {
		return Token{}, err
	}
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return Token{}, err
	}
	if err := writeKey(tmp, key); err != nil {
		os.RemoveAll(tmp)
		return Token{}, err
	}
	if err := os.Rename(tmp, final); err != nil {
		os.RemoveAll(tmp)
		return Token{}, err
	}
	if err := syncDir(s.dir); err != nil {
		return Token{}, err
	}
	s.agents[key] = folder
	return tok, nil
}

// OpenAgent returns a handle on the agent this token belongs to. Opening the
// same agent again returns another handle on the same open ledger.
//
// The first open replays the agent's log, which can take seconds for a
// large agent. It does so without the store's lock, so other agents open,
// close and work as usual meanwhile; only opens of the same agent wait for
// it, and then share its ledger (or its error).
func (s *Store) OpenAgent(tok Token) (*Agent, error) {
	key := keyOf(tok)
	s.mu.Lock()
	for {
		// Its last handle is closing right now: wait, since a second
		// ledger on the same files would be a second writer.
		if c := s.closing[key]; c != nil {
			s.mu.Unlock()
			<-c.done
			s.mu.Lock()
			if s.closing[key] == c {
				delete(s.closing, key)
			}
			continue
		}
		// Another call is replaying it: wait and share the outcome.
		if o := s.opening[key]; o != nil {
			s.mu.Unlock()
			replayWait()
			<-o.ready
			if o.err != nil {
				return nil, o.err
			}
			s.mu.Lock()
			continue // it is in open now, or already closing again
		}
		break
	}
	if s.closed {
		s.mu.Unlock()
		return nil, ErrClosed
	}
	folder, ok := s.agents[key]
	if !ok {
		s.mu.Unlock()
		return nil, ErrBadToken
	}
	if sh := s.open[key]; sh != nil {
		sh.handles++
		s.mu.Unlock()
		return &Agent{s: s, key: key, sh: sh}, nil
	}

	// First open: list it as opening, then replay without the lock.
	sh := &shared{ready: make(chan struct{}), done: make(chan struct{})}
	s.opening[key] = sh
	s.mu.Unlock()
	led, rep, err := openLedger(filepath.Join(s.dir, folder), logfile.Options{})

	s.mu.Lock()
	delete(s.opening, key)
	if err == nil && s.closed {
		// The store closed during the replay and waits for this ledger to
		// close before it releases the folder (see Close).
		s.mu.Unlock()
		err = errors.Join(ErrClosed, led.Close())
	} else if err == nil {
		sh.led, sh.report, sh.handles = led, rep, 1
		s.open[key] = sh
		s.mu.Unlock()
	} else {
		s.mu.Unlock()
	}
	sh.err = err
	close(sh.ready) // after err is set: waiters read it once ready is closed
	if err != nil {
		return nil, err
	}
	return &Agent{s: s, key: key, sh: sh}, nil
}

// DeleteAgent removes the agent this token belongs to, and all its files.
// It refuses while any handle on the agent is open.
//
// Deleting removes the files; it does not wipe the disk. Copies in backups
// and snapshots remain, and the SSD may keep old blocks (see README Limits).
func (s *Store) DeleteAgent(tok Token) error {
	key := keyOf(tok)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	folder, ok := s.agents[key]
	if !ok {
		return ErrBadToken
	}
	if s.opening[key] != nil || s.open[key] != nil || s.closing[key] != nil {
		return ErrAgentInUse
	}
	// Rename first, so the agent disappears in one atomic step; a crash
	// during the slower RemoveAll leaves a temporary folder that Open
	// finishes removing.
	tmp, err := s.tmpPath()
	if err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(s.dir, folder), tmp); err != nil {
		return err
	}
	if err := syncDir(s.dir); err != nil {
		return err
	}
	delete(s.agents, key)
	return os.RemoveAll(tmp)
}

// Close closes every open agent, then releases the folder for the next
// Open. Handles still held fail with ErrClosed.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		// Another Close is running or done. It lets go of mu while it
		// waits for replays, so wait for it to finish: returning sooner
		// would let the caller reopen the folder while files are open.
		s.mu.Unlock()
		<-s.closeDone
		return nil
	}
	defer s.mu.Unlock()
	defer close(s.closeDone) // runs first: after the folder is released
	s.closed = true
	s.shut.Store(true)
	// Agents being replayed right now: wait for each, without mu, which
	// its replay needs to finish. It sees closed and closes its own
	// ledger, so no file stays open once the folder is released.
	for len(s.opening) > 0 {
		var o *shared
		for _, o = range s.opening {
			break
		}
		s.mu.Unlock()
		<-o.ready
		s.mu.Lock()
	}
	var errs []error
	for key, sh := range s.open {
		errs = append(errs, sh.led.Close())
		delete(s.open, key)
	}
	// Agents whose last handle is closing right now: their files must be
	// closed before the folder is released.
	for key, sh := range s.closing {
		<-sh.done
		delete(s.closing, key)
	}
	// Last: another process may open the folder as soon as this returns.
	errs = append(errs, s.lock.Close())
	return errors.Join(errs...)
}

// Agent is a handle on one agent's memory. Every method acts on this agent
// only; none takes an agent name or id.
//
// A handle from OpenAgent sees the whole agent. One from Scope sees only
// part of it: see Scope.
type Agent struct {
	s      *Store
	key    [32]byte
	sh     *shared
	closed atomic.Bool

	scope string        // where it writes, and what it sees; "" = the whole agent
	cite  []string      // scopes it may also read and use as parents
	ttl   time.Duration // how long what it writes lasts; 0 = forever
}

// Scope returns a new handle on the same agent that sees only the scope at
// path and the scopes below it, plus the scopes in cite, which it may read
// and use as parents but never write to or recall. A scope is a path such
// as "customers/acme"; the levels are 1-64 characters of a-z, 0-9, ".",
// "_" and "-". It is created by the first write into it.
//
// With the handle:
//   - AddLot and Remember write into path;
//   - Get, Active and Search see path and below, and the cite scopes;
//     anything else is reported as ErrUnknownID, as if it did not exist;
//   - Recall and WouldRecall take only ids in path or below, and return
//     only the removed memories this handle can see (a recall still
//     removes everything that depended on the target, wherever it is);
//   - Compact, CreateIndex, DropIndex and CreateScope return ErrNeedRoot.
//
// path must be inside this handle's own scope, and every cite scope inside
// what this handle can see: a handle can only narrow. Cite needs a path:
// with path "" the handle is the whole agent, so it is refused. Close it like any
// handle. It is a filter chosen by the caller, not a permission: whoever
// holds the token can open the whole agent.
func (a *Agent) Scope(path string, cite ...string) (*Agent, error) {
	if err := ledger.CheckScope(path); err != nil {
		return nil, err
	}
	// Scope("") is the whole agent, which sees everything already: cite
	// there would read as a limit that does not exist.
	if path == "" && len(cite) > 0 {
		return nil, fmt.Errorf("%w: cite needs a scope to write to", ErrBadArgument)
	}
	if !inScope(path, a.scope) {
		return nil, fmt.Errorf("%w: %q is not inside this handle's scope %q", ErrBadArgument, path, a.scope)
	}
	for _, c := range cite {
		if err := ledger.CheckScope(c); err != nil {
			return nil, err
		}
		if !a.sees(c) {
			return nil, fmt.Errorf("%w: %q is not visible to this handle", ErrBadArgument, c)
		}
	}
	return a.derive(func(h *Agent) { h.scope, h.cite = path, slices.Clone(cite) })
}

// TTL returns a new handle on the same agent, with the same scope, whose
// AddLot and Remember write items that expire d from the moment they are
// written. Once an item has expired, it reads as not alive and without its
// text, and it is gone from Active and Search; a memory built from it
// expires with it unless another of its legs lives on. Expire then records
// it for good. The text stays on disk until Compact: to remove something
// at once, Recall it with Erase. Close it like any handle.
//
// ParseTTL reads durations such as "30d" or "12h".
func (a *Agent) TTL(d time.Duration) (*Agent, error) {
	if d < time.Second {
		return nil, fmt.Errorf("%w: a TTL must be at least one second, got %v", ErrBadArgument, d)
	}
	return a.derive(func(h *Agent) { h.ttl = d })
}

// derive returns a new handle on a's agent, a copy of a changed by set.
func (a *Agent) derive(set func(*Agent)) (*Agent, error) {
	s := a.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if a.closed.Load() || s.closed || s.open[a.key] != a.sh {
		return nil, ErrClosed
	}
	a.sh.handles++
	h := &Agent{s: s, key: a.key, sh: a.sh, scope: a.scope, cite: a.cite, ttl: a.ttl}
	set(h)
	return h, nil
}

// ParseTTL reads a duration for TTL: a number and a unit, d (days), h, m
// or s, such as "30d", "12h" or "90m"; Go durations such as "1h30m" work
// too.
func ParseTTL(s string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.ParseUint(days, 10, 16)
		if err == nil && n > 0 {
			return time.Duration(n) * 24 * time.Hour, nil
		}
	} else if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d, nil
	}
	return 0, fmt.Errorf("%w: TTL %q: use a number and d, h, m or s, such as 30d", ErrBadArgument, s)
}

// ParseWhen reads a point in time for a Filter, as a person or a model
// would write it: an age such as "7d", "12h" or "90m" (that long before
// now, as for ParseTTL), a date such as "2025-06-01" (its start, UTC), or
// an RFC 3339 time such as "2025-06-01T09:30:00Z".
func ParseWhen(s string, now time.Time) (time.Time, error) {
	if d, err := ParseTTL(s); err == nil {
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("%w: time %q: use an age such as 7d, a date such as 2025-06-01, or an RFC 3339 time", ErrBadArgument, s)
}

// Filter narrows ActiveWhere and SearchWhere. Each field that is set must
// match; the zero Filter matches everything. There are no operators: a
// few plain fields a model can fill in.
type Filter struct {
	// Since and Until keep what was written at or after Since and before
	// Until; the zero time is no limit. A memory's time is when it was
	// remembered, not when its sources were.
	Since, Until time.Time
	// SourceType keeps lots of this source type and the memories learned
	// from one, through any leg ("what did the emails tell me?").
	SourceType string
	// From keeps this lot or memory and everything learned from it,
	// through any leg ("what came of this document?").
	From ID
}

// ledgerFilter checks f for handle a and converts it for the ledger.
func (a *Agent) ledgerFilter(l *ledger.Ledger, f Filter) (ledger.Filter, error) {
	out := ledger.Filter{SourceType: f.SourceType, From: f.From}
	if !f.Since.IsZero() {
		out.Since = max(f.Since.UnixMilli(), 1)
	}
	if !f.Until.IsZero() {
		out.Until = max(f.Until.UnixMilli(), 1)
	}
	if f.From != 0 {
		if err := a.check(l, f.From, false); err != nil {
			return out, err
		}
	}
	return out, nil
}

// place is where a's writes go and how long they last.
func (a *Agent) place() (ledger.Place, error) {
	p := ledger.Place{Scope: a.scope}
	if a.ttl > 0 {
		end := time.Now().Add(a.ttl + time.Second - 1).Unix() // rounded up to the second
		if end > math.MaxUint32 {
			return p, fmt.Errorf("%w: a TTL of %v ends after 2106", ErrBadArgument, a.ttl)
		}
		p.Expires = uint32(end)
	}
	return p, nil
}

// ScopePath returns the scope this handle writes to and sees ("" for the
// whole agent).
func (a *Agent) ScopePath() string { return a.scope }

// inScope reports whether scope path is place or below it. Levels are
// compared whole, so "acme-corp" is not inside "acme".
func inScope(path, place string) bool {
	return place == "" || path == place || strings.HasPrefix(path, place+"/")
}

// sees reports whether something in scope path is visible to a.
func (a *Agent) sees(path string) bool {
	if inScope(path, a.scope) {
		return true
	}
	for _, c := range a.cite {
		if inScope(path, c) {
			return true
		}
	}
	return false
}

// places is what a search or a listing of a covers: nil for the whole
// agent.
func (a *Agent) places() []string {
	if a.scope == "" {
		return nil
	}
	return append([]string{a.scope}, a.cite...)
}

// check returns ErrUnknownID unless id is a lot or memory this handle can
// see (own scope only, if mine), so a scoped handle cannot tell an item
// elsewhere from one that does not exist.
func (a *Agent) check(l *ledger.Ledger, id ID, mine bool) error {
	if a.scope == "" {
		return nil
	}
	path, err := l.ScopeOf(id)
	if err == nil && (mine && inScope(path, a.scope) || !mine && a.sees(path)) {
		return nil
	}
	return fmt.Errorf("%w: %d", ErrUnknownID, id)
}

// visible keeps the ids of ids this handle can see.
func (a *Agent) visible(l *ledger.Ledger, ids []ID) []ID {
	if a.scope == "" {
		return ids
	}
	var out []ID
	for _, id := range ids {
		if a.check(l, id, false) == nil {
			out = append(out, id)
		}
	}
	return out
}

// root returns the ledger, or ErrNeedRoot for a scoped handle.
func (a *Agent) root() (*ledger.Ledger, error) {
	l, err := a.ledger()
	if err == nil && a.scope != "" {
		return nil, ErrNeedRoot
	}
	return l, err
}

func (a *Agent) ledger() (*ledger.Ledger, error) {
	if a.closed.Load() || a.s.shut.Load() {
		return nil, ErrClosed
	}
	return a.sh.led, nil
}

// Report says what opening this agent's log found (records, how many came
// from the snapshot, any torn tail cut off), so a recovery is never silent.
// It is the same for every handle: ids are numbered across the whole
// agent, so a scoped handle can tell from Records, as from the ids it is
// given, how much was written in total, but not where or what.
func (a *Agent) Report() Report { return a.sh.report }

// AddLot registers a source, in this handle's scope. See
// ledger.Ledger.AddLot.
func (a *Agent) AddLot(sourceType string, data []byte) (ID, error) {
	l, err := a.ledger()
	if err != nil {
		return 0, err
	}
	p, err := a.place()
	if err != nil {
		return 0, err
	}
	return l.AddLotIn(p, sourceType, data)
}

// Remember stores a memory with the legs it was learned from, in this
// handle's scope. Every parent must be visible to this handle, and in a
// scope this one may depend on (ErrScopeLink).
func (a *Agent) Remember(data []byte, legs ...Leg) (ID, error) {
	l, err := a.ledger()
	if err != nil {
		return 0, err
	}
	for _, leg := range legs {
		for _, p := range leg {
			if err := a.check(l, p, false); err != nil {
				return 0, err
			}
		}
	}
	p, err := a.place()
	if err != nil {
		return 0, err
	}
	return l.RememberIn(p, data, legs...)
}

// Summarize stores a summary of sources (lots or memories), in this
// handle's scope. It is a memory with role RoleSummary and one leg holding
// every source, so recalling any one of them removes it: it holds that
// source's text. Rewritable then names the sources left, so a new summary
// can be written from them. cheesedb never writes one itself.
func (a *Agent) Summarize(data []byte, sources ...ID) (ID, error) {
	l, err := a.ledger()
	if err != nil {
		return 0, err
	}
	for _, p := range sources {
		if err := a.check(l, p, false); err != nil {
			return 0, err
		}
	}
	p, err := a.place()
	if err != nil {
		return 0, err
	}
	p.Role = RoleSummary
	return l.RememberIn(p, data, Leg(sources))
}

// Rewritable takes the id given to Recall and what Recall returned, and
// lists the summaries among them that still have live sources this handle
// can see: each died because one source went away, and a new summary can
// be written from the rest (with Summarize). Ask right after the recall:
// nothing links a new summary to the old one, so later calls cannot tell
// which were already rewritten.
func (a *Agent) Rewritable(recalled ID, removed []ID) ([]Rewrite, error) {
	l, err := a.ledger()
	if err != nil {
		return nil, err
	}
	var out []Rewrite
	for _, r := range l.Rewritable(recalled, a.visible(l, removed)) {
		if r.Sources = a.visible(l, r.Sources); len(r.Sources) > 0 {
			out = append(out, r)
		}
	}
	return out, nil
}

// Expire makes expiries permanent: every lot and memory whose own expiry
// has passed is recalled (Fair, reason Expired), with what depended on it
// alone. Reads hide expired items already; this records it in the log.
// The text stays until Compact. It returns how many items it recalled. It
// refuses (ErrClock) while the clock reads earlier than the newest
// record's time, since a wrong clock would expire the wrong things for
// good. Run it from time to time: cheesedb serve and the cheesedb command
// do.
func (a *Agent) Expire() (int, error) {
	l, err := a.root()
	if err != nil {
		return 0, err
	}
	return l.Expire()
}

// Recall recalls a lot or memory and returns the memories that died (for
// a scoped handle, those it can see; RecallCount also counts the rest).
func (a *Agent) Recall(id ID, m Mode, r Reason) ([]ID, error) {
	res, err := a.RecallCount(id, m, r)
	return res.Removed, err
}

// RecallResult is what a recall removed, or would remove.
type RecallResult struct {
	Removed   []ID // the memories this handle can see
	Elsewhere int  // how many more, outside this handle's view
}

// RecallCount is Recall that also counts the memories removed outside
// this handle's view, without saying which: a recall from a plain scope
// still removes what other scopes built on the target. Always 0 for a
// root handle, and for a tenant, which nothing outside depends on.
func (a *Agent) RecallCount(id ID, m Mode, r Reason) (RecallResult, error) {
	l, err := a.ledger()
	if err != nil {
		return RecallResult{}, err
	}
	if err := a.check(l, recallScope(l, id), true); err != nil {
		return RecallResult{}, err
	}
	removed, err := l.Recall(id, m, r)
	return a.split(l, removed), err
}

// RecallOptions are the optional parts of a recall (RecallWith).
type RecallOptions struct {
	// Cause is the lot or memory that showed the recalled item was wrong,
	// such as the user's correction; 0 for none. It is kept in the RECALL
	// record for good, erasure included, and Get reports it
	// (Item.RecalledBecause): the answer to "why was this removed?". It
	// must be a live lot or memory this handle can see, not the recalled
	// item, and not removed by this recall.
	Cause ID
	// Expect, if set, makes the recall happen only if it would remove
	// exactly this, as WouldRecallCount reported it. The check and the
	// recall happen under the agent's write lock, so nothing can change in
	// between: if another writer made something new depend on the item
	// since the preview, the recall removes nothing and returns ErrChanged.
	// Use it when a person or a model approved a preview, so the recall
	// never removes more than they saw.
	Expect *RecallResult
}

// RecallWith is RecallCount with options: a cause to record, and what the
// recall is expected to remove.
//
// With reason Outdated (mode Fair) it removes nothing: it hides memory id
// from Active and Search, because the newer memory o.Cause replaces it, or
// retires it if o.Cause is 0. The memory stays alive and readable, and
// shows again if o.Cause is later recalled. Get reports the RECALL record
// that hides it (Item.OutdatedRecord); recalling that record (Fair,
// Untrusted) undoes the outdate.
func (a *Agent) RecallWith(id ID, m Mode, r Reason, o RecallOptions) (RecallResult, error) {
	l, err := a.ledger()
	if err != nil {
		return RecallResult{}, err
	}
	if err := a.check(l, recallScope(l, id), true); err != nil {
		return RecallResult{}, err
	}
	if o.Cause != 0 {
		if err := a.check(l, o.Cause, false); err != nil {
			return RecallResult{}, err
		}
	}
	var ok func([]ID) bool
	if want := o.Expect; want != nil {
		ok = func(would []ID) bool {
			got := a.split(l, would)
			return got.Elsewhere == want.Elsewhere && slices.Equal(got.Removed, want.Removed)
		}
	}
	removed, err := l.RecallWith(id, m, r, o.Cause, ok)
	return a.split(l, removed), err
}

// recallScope is the item whose scope decides whether a handle may recall
// id: id itself, or, for an Outdated RECALL record, the memory it hides.
func recallScope(l *ledger.Ledger, id ID) ID {
	if t := l.OutdatedTarget(id); t != 0 {
		return t
	}
	return id
}

// split divides removed into what a sees and a count of the rest.
func (a *Agent) split(l *ledger.Ledger, removed []ID) RecallResult {
	seen := a.visible(l, removed)
	return RecallResult{Removed: seen, Elsewhere: len(removed) - len(seen)}
}

// CreateScope creates the scope at path, of kind k: plain, tenant or
// shared (see ARCHITECTURE.md section 10). Missing scopes above it are
// created as plain ones. A scope's kind never changes: creating it again
// with the same kind does nothing, with another returns ErrScopeExists.
// Create tenants and shared scopes before writing into them: a write into
// a missing scope creates it as plain.
func (a *Agent) CreateScope(path string, k ScopeKind) error {
	l, err := a.root()
	if err != nil {
		return err
	}
	return l.CreateScope(path, k)
}

// EraseScope erases the scope at path and everything in it and below it:
// every lot and memory dies (as if each were recalled Fair), and their
// text, their vectors and the scope names are erased from disk. For a
// tenant nothing outside it is touched; erasing a plain scope also
// removes what elsewhere depended on it alone. It returns the memories
// that died, to remove from other stores too. Root handles only
// (ErrNeedRoot). It cannot be undone; afterwards the path is free, and a
// write into it creates a new, empty scope.
func (a *Agent) EraseScope(path string) ([]ID, error) {
	l, err := a.root()
	if err != nil {
		return nil, err
	}
	return l.EraseScope(path)
}

// WouldRecall returns the memories Recall(id, m, ...) would remove now,
// without changing anything, so a program can ask a person before a
// permanent recall. A write in between can change the answer; Recall
// returns what it actually removed. A scoped handle gets only what it can
// see: show a person WouldRecallCount instead, which counts the rest.
func (a *Agent) WouldRecall(id ID, m Mode) ([]ID, error) {
	res, err := a.WouldRecallCount(id, m)
	return res.Removed, err
}

// WouldRecallCount is WouldRecall that also counts the memories the
// recall would remove outside this handle's view (see RecallCount).
func (a *Agent) WouldRecallCount(id ID, m Mode) (RecallResult, error) {
	l, err := a.ledger()
	if err != nil {
		return RecallResult{}, err
	}
	if err := a.check(l, id, true); err != nil {
		return RecallResult{}, err
	}
	removed, err := l.WouldRecall(id, m)
	return a.split(l, removed), err
}

// Active returns the ids of this agent's live memories (for a scoped
// handle, those it can see).
func (a *Agent) Active() ([]ID, error) {
	l, err := a.ledger()
	if err != nil {
		return nil, err
	}
	return l.ActiveIn(a.places()...)
}

// ActiveWhere is Active for the live memories that also match f.
func (a *Agent) ActiveWhere(f Filter) ([]ID, error) {
	l, err := a.ledger()
	if err != nil {
		return nil, err
	}
	lf, err := a.ledgerFilter(l, f)
	if err != nil {
		return nil, err
	}
	return l.ActiveWhere(lf, a.places()...)
}

// Get returns one of this agent's lots or memories.
func (a *Agent) Get(id ID) (Item, error) {
	l, err := a.ledger()
	if err != nil {
		return Item{}, err
	}
	if err := a.check(l, id, false); err != nil {
		return Item{}, err
	}
	it, err := l.Get(id)
	if err != nil {
		return it, err
	}
	return a.limit(l, it), nil
}

// limit hides from a scoped handle what lies outside its view: it sees
// only the parents it could Get itself (an id outside its view would tell
// it something exists there), counted in Hidden, and no cause from outside.
func (a *Agent) limit(l *ledger.Ledger, it Item) Item {
	if a.scope == "" {
		return it
	}
	legs := it.Legs[:0:0]
	for _, leg := range it.Legs {
		seen := a.visible(l, leg)
		it.Hidden += len(leg) - len(seen)
		if len(seen) > 0 {
			legs = append(legs, seen)
		}
	}
	it.Legs = legs
	if it.RecalledBecause != 0 && a.check(l, it.RecalledBecause, false) != nil {
		it.RecalledBecause = 0 // a cause outside the view stays unnamed, like a parent
	}
	if it.OutdatedBy != 0 && a.check(l, it.OutdatedBy, false) != nil {
		it.OutdatedBy = 0 // the same for a replacement outside the view
	}
	return it
}

// Scopes lists the scopes this handle can see, in path order, with how
// many live lots and memories each holds (not counting the scopes below
// it). Erased scopes are not listed.
func (a *Agent) Scopes() ([]ScopeInfo, error) {
	l, err := a.ledger()
	if err != nil {
		return nil, err
	}
	all := l.Scopes()
	if a.scope == "" {
		return all, nil
	}
	var out []ScopeInfo
	for _, sc := range all {
		if a.sees(sc.Path) {
			out = append(out, sc)
		}
	}
	return out, nil
}

// Trace returns a lot or memory and every lot and memory it was built on,
// down to the lots, with their legs, status and source types: the answer
// to "why does the agent believe this?". It only reads. Erased records
// appear with their structure but no text.
//
// A scoped handle traces only what it can see: nodes outside its view are
// left out, and each node it keeps shows only visible parents (as Get).
func (a *Agent) Trace(id ID) (Trace, error) {
	l, err := a.ledger()
	if err != nil {
		return Trace{}, err
	}
	if err := a.check(l, id, false); err != nil {
		return Trace{}, err
	}
	t, err := l.Trace(id)
	if err != nil || a.scope == "" {
		return t, err
	}
	nodes := t.Nodes[:0:0]
	for _, n := range t.Nodes {
		if a.check(l, n.ID, false) == nil {
			nodes = append(nodes, TraceNode{Item: a.limit(l, n.Item)})
		}
	}
	t.Nodes = nodes
	return t, nil
}

// Compact erases the content of every dead lot or memory that still has it
// (for example those recalled as Untrusted) and returns how many. It runs
// only when called. It also erases the vectors of dead items, and vectors
// replaced by a newer one, in every index (not counted).
func (a *Agent) Compact() (int, error) {
	l, err := a.root()
	if err != nil {
		return 0, err
	}
	return l.Compact()
}

// Verify checks this agent's whole log on disk and returns its head
// fingerprint. Keep the head somewhere else to detect a rebuilt or
// shortened log later. Opening from a snapshot does not re-read older
// records, so Verify is the full check (ARCHITECTURE.md section 6).
func (a *Agent) Verify() ([32]byte, error) {
	l, err := a.ledger()
	if err != nil {
		return [32]byte{}, err
	}
	return l.Verify()
}

// CreateIndex creates an empty vector index for vectors of dims values.
// label is free text kept with it, such as the embedding model's name;
// cheesedb never reads it. Vectors from different models cannot be
// compared, so use one index per model. See ARCHITECTURE.md section 9.
//
// cheesedb never calls a model: the caller computes every vector.
func (a *Agent) CreateIndex(name string, dims int, label string) error {
	l, err := a.root()
	if err != nil {
		return err
	}
	return l.CreateIndex(name, dims, label)
}

// DropIndex deletes an index and every vector in it. It is also how to
// recover from a damaged index: drop it, create it, embed again.
func (a *Agent) DropIndex(name string) error {
	l, err := a.root()
	if err != nil {
		return err
	}
	return l.DropIndex(name)
}

// Indexes describes this agent's indexes, in name order. It reads each
// one from disk the first time, to count its vectors. A scoped handle gets
// Vectors and Report as zero: they count every scope.
func (a *Agent) Indexes() ([]IndexInfo, error) {
	l, err := a.ledger()
	if err != nil {
		return nil, err
	}
	infos := l.Indexes()
	if a.scope != "" {
		for i := range infos {
			infos[i].Vectors, infos[i].Report = 0, Report{}
		}
	}
	return infos, nil
}

// Embed stores vec as the vector of lot or memory id in the named index,
// replacing any earlier one. id must be alive. A scoped handle embeds only
// items in its own scope: a cited scope is read only, and its vectors are
// what every other handle searches. The vector is scaled to
// length 1 before it is stored; NaN, infinity, an all-zero vector or the
// wrong number of values are refused with ErrBadVector.
//
// A Recall removes the vectors of everything it removes at once; with
// Erase, they are erased from disk too.
func (a *Agent) Embed(index string, id ID, vec []float32) error {
	l, err := a.ledger()
	if err != nil {
		return err
	}
	if err := a.check(l, id, true); err != nil {
		return err
	}
	return l.Embed(index, id, vec)
}

// EmbedBatch is Embed for many vectors, sharing one disk sync per batch of
// up to 1 MiB (about 320 vectors of 768 values). Every item is checked
// before anything is written. If a write fails, the batches before it are
// stored; embedding them again is harmless.
func (a *Agent) EmbedBatch(index string, items []Embedding) error {
	l, err := a.ledger()
	if err != nil {
		return err
	}
	for _, it := range items {
		if err := a.check(l, it.ID, true); err != nil {
			return err
		}
	}
	return l.EmbedBatch(index, items)
}

// Search returns up to k lots or memories whose vectors are closest to
// query (cosine similarity), best first. Every result is alive. Read the
// text with Get. The search is exact: it compares query with every vector.
// The first search of an index reads it from disk. A scoped handle
// searches only what it can see, and still gets the exact top k of that.
func (a *Agent) Search(index string, query []float32, k int) ([]Hit, error) {
	l, err := a.ledger()
	if err != nil {
		return nil, err
	}
	return l.Search(index, query, k, a.places()...)
}

// SearchWhere is Search among the lots and memories that also match f:
// still the exact top k among them.
func (a *Agent) SearchWhere(index string, query []float32, k int, f Filter) ([]Hit, error) {
	l, err := a.ledger()
	if err != nil {
		return nil, err
	}
	lf, err := a.ledgerFilter(l, f)
	if err != nil {
		return nil, err
	}
	return l.SearchWhere(index, query, k, lf, a.places()...)
}

// SearchTypical is SearchWhere, also returning how the query scores against
// everything the search could return: the median score of a fixed sample
// of it (Typical.Median) and how many there are (Typical.Rows). When nothing
// is about the query, the top k still exist but score about the same as
// everything else; comparing each hit with the median tells the two cases
// apart. What margin counts as standing out depends on the embedding
// model, so the caller decides.
func (a *Agent) SearchTypical(index string, query []float32, k int, f Filter) ([]Hit, Typical, error) {
	l, err := a.ledger()
	if err != nil {
		return nil, Typical{}, err
	}
	lf, err := a.ledgerFilter(l, f)
	if err != nil {
		return nil, Typical{}, err
	}
	return l.SearchTypical(index, query, k, lf, a.places()...)
}

// VerifyIndex checks one index's log on disk like Verify checks the main
// log, and returns the index's own head fingerprint. Indexes never change
// the head that Verify returns.
func (a *Agent) VerifyIndex(index string) ([32]byte, error) {
	l, err := a.ledger()
	if err != nil {
		return [32]byte{}, err
	}
	return l.VerifyIndex(index)
}

// Close releases this handle. The agent's ledger closes when its last
// handle does.
func (a *Agent) Close() error {
	if a.closed.Swap(true) {
		return nil
	}
	s := a.s
	s.mu.Lock()
	if s.open[a.key] != a.sh {
		s.mu.Unlock()
		return nil // the store was closed, and the ledger with it
	}
	a.sh.handles--
	if a.sh.handles > 0 {
		s.mu.Unlock()
		return nil
	}
	// Closing the ledger waits for its write in progress, which can take
	// a while (a large Embed, a Compact), so it runs without mu: other
	// agents must not wait for it. Meanwhile the agent is listed as
	// closing, so OpenAgent waits and DeleteAgent refuses.
	delete(s.open, a.key)
	s.closing[a.key] = a.sh
	s.mu.Unlock()
	err := a.sh.led.Close()
	close(a.sh.done) // before taking mu: Store.Close may hold it, waiting for this
	s.mu.Lock()
	if s.closing[a.key] == a.sh {
		delete(s.closing, a.key)
	}
	s.mu.Unlock()
	return err
}

// tmpPath returns a fresh temporary folder path inside the store. The name
// is random rather than built from the agent's folder name: that name can
// already be 254 characters, and a prefix would push it past the 255-byte
// limit on file names.
func (s *Store) tmpPath() (string, error) {
	var r [8]byte
	if _, err := rand.Read(r[:]); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, tmpPrefix+hex.EncodeToString(r[:])), nil
}

// writeKey writes agent.key into a new agent folder and fsyncs it. The
// folder is renamed into place afterwards, which is what makes it visible.
func writeKey(dir string, key [32]byte) error {
	b := make([]byte, keySize)
	b[0] = keyVersion
	copy(b[1:], key[:])
	binary.LittleEndian.PutUint32(b[33:], crc32.Checksum(b[:33], castagnoli))
	f, err := os.OpenFile(filepath.Join(dir, keyFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = syncDir(dir)
	}
	return err
}

func readKey(dir string) ([32]byte, error) {
	b, err := os.ReadFile(filepath.Join(dir, keyFile))
	if errors.Is(err, fs.ErrNotExist) {
		return [32]byte{}, fmt.Errorf("%w: agent folder %s has no %s", ErrCorrupt, filepath.Base(dir), keyFile)
	}
	if err != nil {
		return [32]byte{}, err
	}
	if len(b) != keySize || b[0] != keyVersion ||
		crc32.Checksum(b[:33], castagnoli) != binary.LittleEndian.Uint32(b[33:]) {
		return [32]byte{}, fmt.Errorf("%w: %s of agent folder %s is damaged", ErrCorrupt, keyFile, filepath.Base(dir))
	}
	var key [32]byte
	copy(key[:], b[1:33])
	return key, nil
}
