// Package ledger is the memory logic on top of the log: lots (sources),
// memories with legs (how each was learned), and recall (removing a source
// and everything that depended on it).
//
// Every change is first written to the log as a record and only then
// applied to the in-memory state, so replaying the log on Open rebuilds the
// exact same state. A snapshot of the state (snapshot.go) lets Open replay
// only the newest records. See ARCHITECTURE.md sections 1 and 3.
package ledger

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/govinargo-labs/cheesedb/internal/logfile"
	"github.com/govinargo-labs/cheesedb/internal/record"
)

// ID names a record: lot, memory or recall. IDs are 1, 2, 3, ... per ledger.
type ID uint64

// Leg is one independent way a memory was learned. It holds while ALL its
// parents (lots or memories) are alive.
type Leg []ID

// Mode chooses how far a recall reaches.
type Mode uint8

const (
	Fair   Mode = 1 // a memory survives while ANY of its legs is alive
	Strict Mode = 2 // a memory dies if the recalled node is ANYWHERE in its ancestry
)

func (m Mode) valid() bool { return m == Fair || m == Strict }

// Reason says why something is recalled. It is stored in the RECALL record.
type Reason uint8

const (
	Untrusted Reason = 1 // the source was wrong or poisoned
	Erase     Reason = 2 // the content must be erased (redaction)
	Expired   Reason = 3 // its expiry passed (Expire); the content stays until Compact

	// Outdated hides a memory that was right but is no longer current:
	// the cause, if any, is the newer memory that replaces it; none means
	// it is retired. Unlike the others it kills nothing: the memory stays
	// alive for what is built on it, and readable through Get and Trace,
	// but Active and Search skip it while its replacement is alive.
	// Recalling the Outdated RECALL record itself (Fair, Untrusted) undoes
	// it.
	Outdated Reason = 4
)

func (r Reason) valid() bool { return r >= Untrusted && r <= Outdated }

// Role says what a memory is. It is one byte in the MEMORY record's
// structure, kept forever, so more roles can be added later without a
// layout change. Whether a memory is alive is not part of it: that comes
// from the recalls and the clock.
type Role uint8

const (
	RoleMemory  Role = 0 // knowledge learned through its legs
	RoleSummary Role = 1 // a summary of its parents: when one is recalled, it dies and can be rewritten from the rest (Rewritable)
)

func (r Role) valid() bool { return r <= RoleSummary }

// now is the clock reads and Expire use; tests replace it. Replay never
// reads it.
var now = time.Now

// nowSec is now in unix seconds, as expiries are stored.
func nowSec() uint32 { return uint32(min(max(now().Unix(), 1), math.MaxUint32)) }

var (
	ErrUnknownID   = errors.New("ledger: no lot or memory with this id")
	ErrDeadParent  = errors.New("ledger: parent is recalled or dead")
	ErrBadLegs     = errors.New("ledger: invalid legs")
	ErrBadArgument = errors.New("ledger: invalid argument")
	ErrScopeLink   = errors.New("ledger: a memory in this scope may not depend on that parent")
	ErrScopeExists = errors.New("ledger: scope already exists")
	ErrChanged     = errors.New("ledger: nothing recalled, the recall would now remove something else")
)

// Item is what Get returns.
type Item struct {
	ID       ID
	Kind     record.Type // record.TypeLot or record.TypeMemory
	Data     []byte      // nil once redacted
	Alive    bool
	Redacted bool   // the content was erased from disk (Erase or Compact)
	Scope    string // its scope's path, "" for the root
	Expires  int64  // effective expiry in unix seconds (see Place), 0 = never
	Expired  bool   // Expires has passed: the item reads as not alive and without its text
	Written  int64  // when it was written, unix milliseconds
	Role     Role   // memories only: what it is (RoleMemory, RoleSummary)

	// Where it came from, read from its structure, which erasure keeps:
	// a memory's legs, or a lot's source type.
	Legs       []Leg
	SourceType string
	// Hidden counts parents left out of Legs because the handle that read
	// it cannot see them (set by the public package for scoped handles).
	Hidden int

	// RecalledBecause is the lot or memory given as the cause when this
	// item was recalled (see RecallWith); 0 if none was given, or if it
	// died only because something it was built on was recalled.
	RecalledBecause ID

	// OutdatedRecord is the RECALL record (reason Outdated) that hides this
	// memory, 0 if it is not hidden; OutdatedBy is the newer memory that
	// replaces it, 0 if it was retired. Recalling OutdatedRecord undoes it.
	OutdatedRecord, OutdatedBy ID
}

// Place says where a new lot or memory goes and how long it lasts.
type Place struct {
	// Scope is a path such as "customers/acme", "" for the root. Missing
	// scopes on the way are created, as plain scopes, in the same write.
	Scope string
	// Expires is when it expires, in unix seconds; 0 = never. A memory
	// also expires once every leg has a parent that expired (its
	// effective expiry, Item.Expires).
	Expires uint32
	// Role is what a memory is; RoleMemory (0) for lots.
	Role Role
}

// Ledger is one agent's open ledger.
type Ledger struct {
	dir  string
	opts logfile.Options // for the main log and every index log
	log  *logfile.Log

	// write lets one change through at a time. Remember checks its parents are alive and then appends;
	// without this lock a Recall could kill a parent in between, and the
	// log would hold a memory built on a dead parent. Cost: writes to one
	// agent each wait for their own fsync. Different agents are unaffected.
	write sync.Mutex

	// mu guards st for readers. Writers hold it only for the quick
	// in-memory update after the fsync, so reads never wait for the disk.
	mu sync.RWMutex
	st state

	// indexes holds this agent's vector indexes by name, loaded or not
	// (vector.go). Changed only by holders of write, under mu, so a search
	// can look an index up with mu's read lock.
	indexes map[string]*vindex
	closed  bool // set by Close, under write

	types lotTypes // source types for SourceType filters (filter.go), built on first use

	// stateErr is set, under write, if a record reached the log but the
	// state refused it. That cannot happen while the checks before each
	// append hold; if it ever does, the state is behind the log, the next
	// ids would be predicted wrongly, so every later write is refused
	// until the ledger is reopened (as the log does after a failed fsync).
	stateErr error

	// The snapshot on disk (state.snap, snapshot.go). Both are changed
	// only by holders of write, or by Open.
	snapAt  uint64 // records the snapshot on disk covers; 0 if there is none
	snapBad bool   // a redaction failed part way: the state may not match the files, so Close writes no snapshot
}

// Open opens (or creates) the ledger in dir and rebuilds its state: from
// its snapshot and the records after it, or, without a good snapshot, by
// replaying every record. Report.Snapshot says which.
func Open(dir string, opts logfile.Options) (*Ledger, logfile.Report, error) {
	l := &Ledger{dir: filepath.Clean(dir), opts: opts}
	log, rep, err := l.openLog()
	if err != nil {
		return nil, rep, err
	}
	l.log = log
	if err := l.findIndexes(); err != nil {
		log.Close()
		return nil, rep, err
	}

	// An Erase recall is on disk before its content is erased. If a crash
	// came in between, finish the erase now. Erasing is idempotent, so
	// this is safe to repeat.
	if ids := l.st.pendingErase(); len(ids) > 0 {
		// Vectors first, then text, as in Recall: while any text is still
		// on disk, the next Open comes back here.
		//
		// If an index cannot be loaded or written, its vectors cannot be
		// erased, so the text stays too: erasing it alone would leave
		// vectors of it that nothing on the main log points to. The erase
		// stays pending and the Report says why. The agent still opens,
		// so the index can be dropped; the next Open or Compact finishes.
		var errs []error
		for _, ix := range l.sortedIndexes() {
			errs = append(errs, l.load(ix))
		}
		errs = append(errs, l.removeLeftovers(), l.eraseVectors(ids)) // erase what it can
		if err := errors.Join(errs...); err != nil {
			rep.UnfinishedErase, rep.EraseErr = len(ids), err
			return l, rep, nil
		}
		if err := l.redact(ids); err != nil {
			l.closeIndexes()
			log.Close()
			return nil, rep, fmt.Errorf("ledger: finishing an interrupted erase: %w", err)
		}
		rep.FinishedErase = len(ids)
	}
	return l, rep, nil
}

// redact erases ids' content on disk, then records that in the state.
// Callers hold l.write (or are still in Open).
//
// The snapshot is deleted first: it says which records still have their
// content, and the rewrite moves records. A crash in between leaves no
// snapshot, so the next Open replays everything. Close writes a new one.
func (l *Ledger) redact(ids []ID) error {
	if len(ids) == 0 {
		return nil
	}
	if err := removeSnapshot(l.dir); err != nil {
		return fmt.Errorf("ledger: deleting the snapshot before an erase: %w", err)
	}
	l.snapAt = 0
	raw := make([]uint64, len(ids))
	for i, id := range ids {
		raw[i] = uint64(id)
	}
	if err := l.log.Redact(raw); err != nil {
		// Some segments may already be rewritten. The state does not
		// say so, so it must not be saved; the next Open replays.
		l.snapBad = true
		return err
	}
	l.mu.Lock()
	l.st.markRedacted(ids)
	l.mu.Unlock()
	return nil
}

// Verify re-reads the whole log from disk and checks every record, the hash
// chain linking them, and every seal. A full replay at Open did the same,
// so Verify catches files changed since; an Open from a snapshot checked
// only the records after it (and each segment's first and last), so Verify
// is then the only full check. It returns logfile.ErrCorrupt on any mismatch, and
// otherwise the head: the newest record's chain hash, worth keeping
// elsewhere (see logfile.Log.Verify).
func (l *Ledger) Verify() ([32]byte, error) { return l.log.Verify() }

// Close closes the log and every loaded index. Everything acknowledged is
// already on disk. It waits for a write in progress to finish.
//
// If snapshotEvery records were added since the last snapshot, it first
// writes a new one, so the next Open is quick. A snapshot that cannot be
// written is skipped: it holds nothing the log does not, so Close still
// succeeds and the next Open replays more.
func (l *Ledger) Close() error {
	l.write.Lock()
	defer l.write.Unlock()
	if !l.closed && l.snapshotDue() {
		l.saveSnapshot()
	}
	l.closed = true
	return errors.Join(l.closeIndexes(), l.log.Close())
}

// AddLot registers a source in the root scope. sourceType is the
// caller's label for it, such as "user_message" or "web_page"; the engine
// does not judge it.
func (l *Ledger) AddLot(sourceType string, data []byte) (ID, error) {
	return l.AddLotIn(Place{}, sourceType, data)
}

// AddLotIn is AddLot in a given scope and with an expiry.
func (l *Ledger) AddLotIn(p Place, sourceType string, data []byte) (ID, error) {
	if err := checkSourceType(sourceType); err != nil {
		return 0, err
	}
	if p.Role != RoleMemory {
		return 0, fmt.Errorf("%w: a lot has no role", ErrBadArgument)
	}
	names, err := splitScope(p.Scope)
	if err != nil {
		return 0, err
	}
	l.write.Lock()
	defer l.write.Unlock()
	// Reading st without mu is safe here: only holders of l.write change it.
	w, err := l.st.plan(names, Plain)
	if err != nil {
		return 0, err
	}
	pl := place{scope: w.scope, expires: p.Expires}
	return l.appendWithScopes(w, logfile.Entry{Type: record.TypeLot, Structure: encodeLot(pl, sourceType), Data: data},
		func(id ID) error { return l.st.addLot(id, pl) })
}

// Remember stores a memory in the root scope, learned through one or more
// legs. Every parent must be an existing lot or memory that is still
// alive.
func (l *Ledger) Remember(data []byte, legs ...Leg) (ID, error) {
	return l.RememberIn(Place{}, data, legs...)
}

// RememberIn is Remember in a given scope and with an expiry. Every
// parent must also be in a scope this one may depend on (ErrScopeLink):
// the same tenant, a shared scope, or, outside tenants, a plain scope.
func (l *Ledger) RememberIn(p Place, data []byte, legs ...Leg) (ID, error) {
	if !p.Role.valid() {
		return 0, fmt.Errorf("%w: role %d", ErrBadArgument, p.Role)
	}
	legs, err := canonicalLegs(legs)
	if err != nil {
		return 0, err
	}
	names, err := splitScope(p.Scope)
	if err != nil {
		return 0, err
	}
	l.write.Lock()
	defer l.write.Unlock()
	if err := l.st.checkParents(legs, nowSec()); err != nil {
		return 0, err
	}
	w, err := l.st.plan(names, Plain)
	if err != nil {
		return 0, err
	}
	if err := l.st.checkLinks(w.zone, legs); err != nil {
		return 0, err
	}
	pl := place{scope: w.scope, expires: p.Expires}
	return l.appendWithScopes(w, logfile.Entry{Type: record.TypeMemory, Structure: encodeMemory(pl, p.Role, legs), Data: data},
		func(id ID) error { return l.st.addMemory(id, pl, p.Role, legs) })
}

// CreateScope creates the scope at path as a scope of kind k (and any
// missing plain scopes above it). A tenant or shared scope cannot be
// inside another one. If the scope already exists with kind k, it does
// nothing; with another kind, it returns ErrScopeExists.
func (l *Ledger) CreateScope(path string, k ScopeKind) error {
	if !k.valid() {
		return fmt.Errorf("%w: scope kind %d", ErrBadArgument, k)
	}
	names, err := splitScope(path)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return fmt.Errorf("%w: the root scope always exists", ErrBadArgument)
	}
	l.write.Lock()
	defer l.write.Unlock()
	w, err := l.st.plan(names, k)
	if err != nil {
		return err
	}
	if len(w.missing) == 0 {
		if l.st.scopes[w.scope].kind != k {
			return fmt.Errorf("%w: %q", ErrScopeExists, path)
		}
		return nil
	}
	if k != Plain && w.zone != 0 {
		return fmt.Errorf("%w: %q would be a tenant or shared scope inside another one", ErrBadArgument, path)
	}
	_, err = l.appendWithScopes(w, logfile.Entry{}, nil)
	return err
}

// appendWithScopes appends the SCOPE records w plans, then e (unless e has no type),
// in one batch, and applies them to the state, e through add. It returns
// e's id. Callers hold l.write.
func (l *Ledger) appendWithScopes(w scopePlan, e logfile.Entry, add func(ID) error) (ID, error) {
	if l.stateErr != nil {
		return 0, l.stateErr
	}
	entries := w.entries()
	if e.Type != 0 {
		entries = append(entries, e)
	}
	first, err := l.log.AppendBatch(entries)
	if err != nil {
		return 0, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	id := ID(first)
	for _, m := range w.missing {
		if err := l.st.addScope(id, m.parent, m.kind, m.name); err != nil {
			return 0, l.stateBehind(err)
		}
		id++
	}
	if add == nil {
		return 0, nil
	}
	if err := add(id); err != nil {
		return 0, l.stateBehind(err)
	}
	return id, nil
}

// stateBehind records that the state refused a record already in the
// log (see stateErr) and returns the error to report.
func (l *Ledger) stateBehind(err error) error {
	l.stateErr = fmt.Errorf("ledger: a record is on disk but the state refused it (reopen to rebuild): %w", err)
	return l.stateErr
}

// Recall recalls a lot or memory and returns the memories that died because
// of it (in id order), so the caller can remove them elsewhere too, such as
// a vector store. Recall is permanent. Recalling something again is allowed:
// a Strict recall after a Fair one can remove more.
//
// With reason Erase it also erases, before returning, the content of the
// target and of every dead lot or memory below it, and their vectors in
// every index. Memories still alive through another source keep their
// content. If the erase fails, the recall itself is already on disk, and
// the next Open finishes the erase. An Erase is refused, before anything is
// written, while an index cannot be loaded (or a dropped one cannot be
// removed): it could not erase the vectors there.
//
// The dead are removed from every loaded index at once, so no search
// returns them.
func (l *Ledger) Recall(target ID, m Mode, r Reason) ([]ID, error) {
	return l.RecallWith(target, m, r, 0, nil)
}

// RecallWith is Recall with two options.
//
// cause, if not 0, is the lot or memory that showed target was wrong (the
// user's correction, say). It is stored in the RECALL record's structure,
// so "target was recalled because of cause" survives every erase. It must
// be a live lot or memory other than target, and this recall must not
// remove it.
//
// ok, if not nil, must accept what the recall would remove (in id order),
// or nothing is written and RecallWith returns ErrChanged. ok runs while no
// other write can happen, so what it saw is exactly what is removed: a
// preview (WouldRecall) shown to someone, then checked here, can never
// remove more than was shown, even with other writers on this agent. ok
// must not write to l.
//
// With reason Outdated it only hides target (see Outdated) and removes
// nothing; cause is then the newer memory, or 0. Recalling an Outdated
// RECALL record (Fair, Untrusted) shows its memory again.
func (l *Ledger) RecallWith(target ID, m Mode, r Reason, cause ID, ok func(removed []ID) bool) ([]ID, error) {
	if !m.valid() || !r.valid() {
		return nil, fmt.Errorf("%w: mode %d, reason %d", ErrBadArgument, m, r)
	}
	l.write.Lock()
	defer l.write.Unlock()
	if l.stateErr != nil {
		return nil, l.stateErr
	}
	l.mu.RLock()
	undo := l.st.outdateTarget(target) != 0
	l.mu.RUnlock()
	if r == Outdated || undo {
		return nil, l.hide(target, m, r, cause, ok)
	}
	if !l.st.isLotOrMemory(target) {
		return nil, fmt.Errorf("%w: %d", ErrUnknownID, target)
	}
	if cause != 0 || ok != nil {
		// The read lock is dropped before ok runs, so ok may read l
		// (a scoped handle looks up scopes); the write lock, held until
		// the end, keeps the state as it was.
		l.mu.RLock()
		would := l.st.wouldRemove(target, m)
		err := l.st.checkCause(cause, target, would, nowSec())
		l.mu.RUnlock()
		if err != nil {
			return nil, err
		}
		if ok != nil && !ok(would) {
			return nil, ErrChanged
		}
	}
	if r == Erase {
		if err := l.loadAll(); err != nil {
			return nil, fmt.Errorf("ledger: nothing recalled, an index cannot be erased: %w", err)
		}
	}
	id, err := l.log.AppendBatch([]logfile.Entry{{Type: record.TypeRecall, Structure: encodeRecall(target, m, r, cause)}})
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	removed, err := l.st.recall(ID(id), target, m)
	if err == nil {
		l.st.noteCause(ID(id), target, cause)
	}
	var erase []ID
	if err == nil && r == Erase {
		l.st.eraseTargets = append(l.st.eraseTargets, target)
		erase = l.st.eraseSet(target)
	}
	l.mu.Unlock()
	if err != nil {
		return nil, l.stateBehind(err)
	}
	l.forgetVectors(target, removed)
	// Vectors before text: if this stops in between, the text is still on
	// disk, so the next Open sees an unfinished erase and finishes both.
	// The other order would leave vectors of erased text with nothing on
	// the main log to say so.
	if err := l.eraseVectors(erase); err != nil {
		return removed, fmt.Errorf("ledger: recall %d is saved, but erasing vectors failed (the next Open retries): %w", id, err)
	}
	if err := l.redact(erase); err != nil {
		return removed, fmt.Errorf("ledger: recall %d is saved, but erasing content failed (the next Open retries): %w", id, err)
	}
	if r != Erase {
		if err := l.eraseDied(append([]ID{target}, removed...)); err != nil {
			return removed, fmt.Errorf("ledger: recall %d is saved, but a removed item also came from an erased source, and erasing it failed (the next Open retries): %w", id, err)
		}
	}
	return removed, nil
}

// eraseDied erases those of ids, which just died without an Erase, that an
// earlier Erase recall covers: a memory learned from an erased source keeps
// its text while another source backs it, and loses it when that one goes
// too. The next Open would erase it anyway; this does it at once. The
// caller holds l.write.
func (l *Ledger) eraseDied(ids []ID) error {
	l.mu.RLock()
	pending := l.st.pendingErase() // in id order; empty if nothing was ever erased
	l.mu.RUnlock()
	if len(pending) == 0 {
		return nil
	}
	died := make(map[ID]bool, len(ids))
	for _, id := range ids {
		died[id] = true
	}
	pending = slices.DeleteFunc(pending, func(id ID) bool { return !died[id] })
	if len(pending) == 0 {
		return nil
	}
	if err := l.loadAll(); err != nil {
		return err
	}
	// Vectors before text, as in Recall.
	if err := l.eraseVectors(pending); err != nil {
		return err
	}
	return l.redact(pending)
}

// OutdatedTarget returns the memory that RECALL record rec hides as
// Outdated, or 0 if rec is not an Outdated record that still applies.
func (l *Ledger) OutdatedTarget(rec ID) ID {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.st.outdateTarget(rec)
}

// hide writes an Outdated RECALL record (r is Outdated), or one that undoes
// it (target is an Outdated RECALL record). Neither removes anything, so
// ok, if set, must accept an empty list. The caller holds l.write.
func (l *Ledger) hide(target ID, m Mode, r Reason, cause ID, ok func([]ID) bool) error {
	if m != Fair {
		return fmt.Errorf("%w: outdating, or undoing it, takes mode Fair", ErrBadArgument)
	}
	if r != Outdated && r != Untrusted {
		return fmt.Errorf("%w: %d is an outdated record; undo it with reason Untrusted (retract), not erase", ErrBadArgument, target)
	}
	now := nowSec()
	l.mu.RLock()
	var err error
	if r == Outdated {
		err = l.st.checkOutdate(target, cause, now)
	} else {
		err = l.st.checkCause(cause, target, nil, now)
	}
	l.mu.RUnlock()
	if err != nil {
		return err
	}
	if ok != nil && !ok(nil) {
		return ErrChanged
	}
	id, err := l.log.AppendBatch([]logfile.Entry{{Type: record.TypeRecall, Structure: encodeRecall(target, m, r, cause)}})
	if err != nil {
		return err
	}
	l.mu.Lock()
	if r == Outdated {
		err = l.st.outdate(ID(id), target, cause)
	} else {
		err = l.st.undoOutdate(ID(id), target)
	}
	l.mu.Unlock()
	if err != nil {
		return l.stateBehind(err)
	}
	return nil
}

// EraseScope erases the scope at path and everything in it: one RECALL
// record (Fair, reason Erase) whose target is the scope's SCOPE record.
// Every lot and memory in the scope or below it dies, as if each were
// recalled Fair, and so does what depended on them alone (for a tenant,
// nothing outside it: ARCHITECTURE.md section 10). Then, as for an Erase
// recall, their content, their vectors and the dead below them are erased,
// and so are the names of the scope and the scopes below it. What is left
// is the skeleton: ids, legs, scope parents and kinds, times. It returns
// the memories that died, in id order.
//
// The path is free again afterwards: a write into it creates a new scope.
func (l *Ledger) EraseScope(path string) ([]ID, error) {
	names, err := splitScope(path)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("%w: the root scope cannot be erased (delete the agent instead)", ErrBadArgument)
	}
	l.write.Lock()
	defer l.write.Unlock()
	if l.stateErr != nil {
		return nil, l.stateErr
	}
	l.mu.RLock()
	sc, found := l.st.findScope(names)
	l.mu.RUnlock()
	if found != len(names) {
		return nil, fmt.Errorf("%w: no scope %q", ErrUnknownID, path)
	}
	if err := l.loadAll(); err != nil {
		return nil, fmt.Errorf("ledger: nothing erased, an index cannot be erased: %w", err)
	}
	id, err := l.log.AppendBatch([]logfile.Entry{{Type: record.TypeRecall, Structure: encodeRecall(sc, Fair, Erase, 0)}})
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	removed, err := l.st.eraseScope(ID(id), sc)
	var erase []ID
	if err == nil {
		erase = l.st.pendingErase()
	}
	l.mu.Unlock()
	if err != nil {
		return nil, l.stateBehind(err)
	}
	// Lots die too, and lots are not in removed: forget every erased id.
	l.forgetVectors(sc, erase)
	if err := l.eraseVectors(erase); err != nil {
		return removed, fmt.Errorf("ledger: erase %d is saved, but erasing vectors failed (the next Open retries): %w", id, err)
	}
	if err := l.redact(erase); err != nil {
		return removed, fmt.Errorf("ledger: erase %d is saved, but erasing content failed (the next Open retries): %w", id, err)
	}
	return removed, nil
}

// ErrClock means Expire was asked to run while the clock reads earlier
// than the newest record's write time: the clock was set back, or was
// wrong when that record was written. Making expiries permanent with a
// wrong clock cannot be undone, so Expire waits until the clock is past it.
var ErrClock = errors.New("ledger: the clock is earlier than the newest record")

// Expire makes expiries permanent: every lot and memory whose own expiry
// has passed is recalled (Fair, reason Expired), which also removes what
// depended on it alone. Reads already hide expired items; this records
// it, so replay, which never reads the clock, agrees. Content stays on
// disk until Compact, as for an Untrusted recall, unless the item also came
// from an erased source. It returns how many items it recalled.
//
// The expiry it acts on is read back from each item's record, not taken
// from memory, so a forged snapshot cannot make it recall live data.
func (l *Ledger) Expire() (int, error) {
	l.write.Lock()
	defer l.write.Unlock()
	if l.stateErr != nil {
		return 0, l.stateErr
	}
	nowS := nowSec()
	if n := len(l.st.nodes); n > 0 {
		last, err := l.log.Read(uint64(n))
		if err != nil {
			return 0, err
		}
		if now().UnixMilli() < last.Written {
			return 0, fmt.Errorf("%w (record %d was written at %s)", ErrClock, n, time.UnixMilli(last.Written).UTC().Format(time.RFC3339))
		}
	}
	if !l.st.expiring {
		return 0, nil
	}
	// In id order, so a lot is recalled before the memories built on it,
	// which its recall may already remove.
	var targets []ID
	for i := range l.st.nodes {
		n := &l.st.nodes[i]
		if (n.kind != record.TypeLot && n.kind != record.TypeMemory) || n.dead || !n.expiredAt(nowS) {
			continue
		}
		r, err := l.log.Read(uint64(i + 1))
		if err != nil {
			return 0, err
		}
		var own place
		if n.kind == record.TypeLot {
			own, _, err = decodeLot(r.Structure, ID(i+1))
		} else {
			own, _, _, err = decodeMemory(r.Structure, ID(i+1))
		}
		if err != nil {
			return 0, err
		}
		// Only its own expiry: one that expires through its parents dies
		// when they are recalled.
		if own.expires != 0 && own.expires <= nowS {
			targets = append(targets, ID(i+1))
		}
	}
	// Leave out targets an earlier target's recall removes anyway (a
	// memory that expired with its source), so each RECALL does something.
	doomed := map[ID]bool{}
	var todo []ID
	for _, t := range targets {
		if doomed[t] {
			continue
		}
		todo = append(todo, t)
		for _, id := range l.st.wouldRemove(t, Fair) {
			doomed[id] = true
		}
	}
	// Many RECALLs per write and fsync: thousands of items expiring at
	// once (a day's chat logs) would otherwise take one fsync each.
	done := 0
	var died []ID
	for len(todo) > 0 {
		chunk := todo[:min(len(todo), expireBatch)]
		todo = todo[len(chunk):]
		entries := make([]logfile.Entry, len(chunk))
		for i, t := range chunk {
			entries[i] = logfile.Entry{Type: record.TypeRecall, Structure: encodeRecall(t, Fair, Expired, 0)}
		}
		first, err := l.log.AppendBatch(entries)
		if err != nil {
			return done, err
		}
		for i, t := range chunk {
			l.mu.Lock()
			removed, err := l.st.recall(ID(first)+ID(i), t, Fair)
			l.mu.Unlock()
			if err != nil {
				return done, l.stateBehind(err)
			}
			l.forgetVectors(t, removed)
			died = append(append(died, t), removed...)
			done++
		}
	}
	if err := l.eraseDied(died); err != nil {
		return done, fmt.Errorf("ledger: the expiries are saved, but an expired item also came from an erased source, and erasing it failed (the next Open retries): %w", err)
	}
	return done, nil
}

// expireBatch is how many RECALL records Expire writes per batch. One is
// about 200 bytes, so a batch stays far below MaxBatchBytes. A variable
// so tests can cross batches without writing thousands of lots.
var expireBatch = 1000

// WouldRecall returns the memories Recall(target, m, ...) would remove if
// it ran now, without recalling or writing anything. Another write can
// change the answer before a Recall that follows, so Recall's own result
// is the one to trust.
func (l *Ledger) WouldRecall(target ID, m Mode) ([]ID, error) {
	if !m.valid() {
		return nil, fmt.Errorf("%w: mode %d", ErrBadArgument, m)
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	if !l.st.isLotOrMemory(target) {
		return nil, fmt.Errorf("%w: %d", ErrUnknownID, target)
	}
	return l.st.wouldRemove(target, m), nil
}

// Rewrite is a summary that died while some of its parents still live.
// The engine does not rewrite it (it never calls a model): the caller may
// write a new summary from Sources and store it with RoleSummary.
type Rewrite struct {
	Summary ID
	Sources []ID // its parents that are still alive, in id order
}

// Rewritable takes what Recall(target, ...) returned and lists the
// summaries among them that still have a live parent. target itself is
// left out: it was recalled on purpose, not because a source went away.
// The old summary stays dead (recall is permanent); nothing links the new
// one to it, so this is the moment to rewrite.
func (l *Ledger) Rewritable(target ID, removed []ID) []Rewrite {
	l.mu.RLock()
	defer l.mu.RUnlock()
	nowS := nowSec()
	var out []Rewrite
	for _, id := range removed {
		if id == target || !l.st.isLotOrMemory(id) {
			continue
		}
		n := l.st.node(id)
		if n.role != RoleSummary {
			continue
		}
		var live []ID
		for _, lg := range n.legs {
			for _, p := range lg.parents {
				if pn := l.st.node(p); !pn.dead && !pn.expiredAt(nowS) {
					live = append(live, p)
				}
			}
		}
		slices.Sort(live)
		if live = slices.Compact(live); len(live) > 0 {
			out = append(out, Rewrite{Summary: id, Sources: live})
		}
	}
	return out
}

// Compact erases the content of every dead lot or memory that still has it,
// for example those recalled as Untrusted, and returns how many it erased.
// It runs only when called (automatic compaction is planned for later).
// The family tree, counters and hash chain are unchanged.
//
// It also erases, in every index, the vectors of dead items and vectors
// replaced by a newer one (not counted in the result). Like an Erase, it
// is refused while an index cannot be loaded.
func (l *Ledger) Compact() (int, error) {
	l.write.Lock()
	defer l.write.Unlock()
	if err := l.loadAll(); err != nil {
		return 0, fmt.Errorf("ledger: nothing compacted: %w", err)
	}
	if err := l.compactVectors(); err != nil {
		return 0, err
	}
	l.mu.RLock()
	ids := l.st.deadWithContent()
	l.mu.RUnlock()
	if err := l.redact(ids); err != nil {
		return 0, err
	}
	return len(ids), nil
}

// Active returns the ids of all live memories, in id order, except those
// hidden as Outdated.
func (l *Ledger) Active() []ID {
	l.mu.RLock()
	defer l.mu.RUnlock()
	var ids []ID
	now := nowSec()
	for i, n := range l.st.nodes {
		if n.kind == record.TypeMemory && !n.dead && !l.st.hidden(ID(i+1), now) {
			ids = append(ids, ID(i+1))
		}
	}
	return ids
}

// ActiveIn is Active for the lots and memories in places (scope paths)
// or below them; see Search for what a place matches.
func (l *Ledger) ActiveIn(places ...string) ([]ID, error) {
	return l.ActiveWhere(Filter{}, places...)
}

// ActiveWhere is ActiveIn for the memories that also match f.
func (l *Ledger) ActiveWhere(f Filter, places ...string) ([]ID, error) {
	in, err := l.keep(places, f)
	if err != nil || in == nil {
		return l.Active(), err
	}
	var ids []ID
	for _, id := range l.Active() {
		if int(id) < len(in) && in[id] {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// ScopeOf returns the scope path of lot or memory id, without reading the
// disk.
func (l *Ledger) ScopeOf(id ID) (string, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if !l.st.isLotOrMemory(id) {
		return "", fmt.Errorf("%w: %d", ErrUnknownID, id)
	}
	return l.st.path(ID(l.st.node(id).scope)), nil
}

// CheckScope reports whether path is a valid scope path ("" is the root).
func CheckScope(path string) error {
	_, err := splitScope(path)
	return err
}

// Get returns a lot or memory: its kind, whether it is alive, and its data,
// read from disk.
func (l *Ledger) Get(id ID) (Item, error) {
	l.mu.RLock()
	ok := l.st.isLotOrMemory(id)
	var it Item
	if ok {
		n := l.st.node(id)
		it = Item{ID: id, Kind: n.kind, Alive: !n.dead, Redacted: n.redacted,
			Scope: l.st.path(ID(n.scope)), Expires: int64(n.expires), Role: n.role}
		if !n.dead && n.expiredAt(nowSec()) {
			it.Alive, it.Expired = false, true
		}
		it.RecalledBecause = l.st.causes[id].cause
		if !n.dead && l.st.hidden(id, nowSec()) {
			o := l.st.outdated[id]
			it.OutdatedRecord, it.OutdatedBy = o.rec, o.by
		}
	}
	l.mu.RUnlock()
	if !ok {
		return Item{}, fmt.Errorf("%w: %d", ErrUnknownID, id)
	}

	r, err := l.log.Read(uint64(id))
	if err != nil {
		return Item{}, err
	}
	if !it.Expired {
		it.Data = r.Data()
	}
	it.Written = r.Written
	if it.Kind == record.TypeLot {
		_, it.SourceType, err = decodeLot(r.Structure, id)
	} else {
		_, _, it.Legs, err = decodeMemory(r.Structure, id)
	}
	if err != nil {
		return Item{}, err
	}
	return it, nil
}

// ScopeInfo describes one scope.
type ScopeInfo struct {
	Path string
	Kind ScopeKind
	Live int // live lots and memories in it (not below it), expired ones excluded
}

// Scopes lists every scope that has not been erased, in path order.
// Counting is one pass over the nodes.
func (l *Ledger) Scopes() []ScopeInfo {
	l.mu.RLock()
	defer l.mu.RUnlock()
	live := map[ID]int{}
	nowS := nowSec()
	for i := range l.st.nodes {
		n := &l.st.nodes[i]
		if (n.kind == record.TypeLot || n.kind == record.TypeMemory) && !n.dead && !n.expiredAt(nowS) && n.scope != 0 {
			live[ID(n.scope)]++
		}
	}
	var out []ScopeInfo
	for sc, n := range l.st.scopes {
		if !l.st.node(sc).dead {
			out = append(out, ScopeInfo{Path: l.st.path(sc), Kind: n.kind, Live: live[sc]})
		}
	}
	slices.SortFunc(out, func(a, b ScopeInfo) int { return strings.Compare(a.Path, b.Path) })
	return out
}
