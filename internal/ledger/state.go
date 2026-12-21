package ledger

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/govinargo-labs/cheesedb/internal/logfile"
	"github.com/govinargo-labs/cheesedb/internal/record"
)

// state is the in-memory picture of a ledger: the family tree, the leg
// counters and the scopes. It is rebuilt by replay, or loaded from a
// snapshot (snapshot.go) and the records after it.
//
// It does no I/O and takes no locks: it only answers "is this allowed?"
// (checkParents) and applies records (addLot, addMemory, recall). Keeping it
// pure means it can be tested without a disk, and, if several writers per
// agent are ever allowed, the same code can move into the committer and run
// there in id order.
type state struct {
	nodes        []node // nodes[id-1]; every record has one, RECALLs included
	eraseTargets []ID   // every id recalled with reason Erase

	// Scopes, by the id of the SCOPE record that made each one. The root
	// scope is 0 and is in neither map.
	scopes map[ID]scopeNode
	names  map[scopeKey]ID // (parent, name) -> scope; erased names are not in it

	// expiring is set once any lot or memory has an expiry, so reads of an
	// agent without any skip the expiry check altogether.
	expiring bool

	// causes maps a recalled lot or memory to the first recall of it that
	// gave a cause. Only recalls with a cause are in it, so it stays small
	// (corrections are rare); nil until the first.
	causes map[ID]recallCause

	// outdated maps each memory hidden by an Outdated recall to that
	// RECALL record and the newer memory (0 = retired). Only hidden
	// memories are in it, so it stays small; nil until the first.
	outdated map[ID]outdatedBy
}

// outdatedBy says which RECALL record hid a memory, and the newer memory
// that replaces it (0 = none).
type outdatedBy struct {
	rec, by ID
}

// hidden reports whether memory id is hidden as Outdated at now: it was
// outdated, and its replacement (if any) is still alive. A replacement
// that dies brings it back, with no record. now 0 ignores expiries.
func (s *state) hidden(id ID, now uint32) bool {
	o, ok := s.outdated[id]
	if !ok {
		return false
	}
	if o.by == 0 {
		return true
	}
	b := s.node(o.by)
	return !b.dead && !b.expiredAt(now)
}

// outdateTarget returns the memory that RECALL record rec still hides as
// Outdated, or 0 if rec is not such a record (or was undone, or replaced
// by a later outdate of the same memory). The map is small, and undo rare.
func (s *state) outdateTarget(rec ID) ID {
	if rec == 0 || rec > ID(len(s.nodes)) || s.node(rec).kind != record.TypeRecall {
		return 0
	}
	for t, o := range s.outdated {
		if o.rec == rec {
			return t
		}
	}
	return 0
}

// checkOutdate checks an outdate of target by cause (0 = retire) at now:
// target is a live memory not already hidden; cause is another live
// memory, not hidden itself (so no loops), and something target's scope
// may depend on, so a memory in a tenant cannot hide one outside it.
func (s *state) checkOutdate(target, cause ID, now uint32) error {
	switch {
	case !s.isLotOrMemory(target):
		return fmt.Errorf("%w: %d", ErrUnknownID, target)
	case s.node(target).kind != record.TypeMemory:
		return fmt.Errorf("%w: %d is a lot; only memories can be outdated (to remove a wrong source, recall it)", ErrBadArgument, target)
	case s.node(target).dead || s.node(target).expiredAt(now):
		return fmt.Errorf("%w: %d is recalled or expired", ErrDeadParent, target)
	case s.hidden(target, now):
		if by := s.outdated[target].by; by != 0 {
			return fmt.Errorf("%w: %d is already outdated by %d; outdate %d instead", ErrBadArgument, target, by, by)
		}
		return fmt.Errorf("%w: %d is already retired", ErrBadArgument, target)
	case cause == 0:
		return nil
	case cause == target:
		return fmt.Errorf("%w: %d cannot replace itself", ErrBadArgument, cause)
	case !s.isLotOrMemory(cause):
		return fmt.Errorf("%w: %d", ErrUnknownID, cause)
	case s.node(cause).kind != record.TypeMemory:
		return fmt.Errorf("%w: %d is a lot; the replacement must be a memory", ErrBadArgument, cause)
	case s.node(cause).dead || s.node(cause).expiredAt(now):
		return fmt.Errorf("%w: the replacement %d is recalled or expired", ErrDeadParent, cause)
	case s.hidden(cause, now):
		return fmt.Errorf("%w: the replacement %d is itself outdated by %d", ErrBadArgument, cause, s.outdated[cause].by)
	case !s.mayDependOn(s.zone(ID(s.node(target).scope)), ID(s.node(cause).scope)):
		return fmt.Errorf("%w: %d is in scope %q, which %d may not depend on, so it cannot replace it",
			ErrScopeLink, cause, s.path(ID(s.node(cause).scope)), target)
	}
	return nil
}

// outdate applies Outdated RECALL record id: target is hidden, replaced by
// cause (0 = retired). An earlier entry for target, whose replacement has
// died since, is overwritten.
func (s *state) outdate(id, target, cause ID) error {
	if err := s.checkNext(id); err != nil {
		return err
	}
	if s.node(target).kind != record.TypeMemory || cause != 0 && (cause == target || s.node(cause).kind != record.TypeMemory) {
		return fmt.Errorf("%w: outdate %d of %d by %d: not memories", errMalformed, id, target, cause)
	}
	s.nodes = append(s.nodes, node{kind: record.TypeRecall})
	if s.outdated == nil {
		s.outdated = map[ID]outdatedBy{}
	}
	s.outdated[target] = outdatedBy{rec: id, by: cause}
	return nil
}

// undoOutdate applies RECALL record id, which recalls the Outdated RECALL
// record rec: the memory rec hid shows again.
func (s *state) undoOutdate(id, rec ID) error {
	if err := s.checkNext(id); err != nil {
		return err
	}
	t := s.outdateTarget(rec)
	if t == 0 {
		return fmt.Errorf("%w: recall %d targets %d, not an outdated record", errMalformed, id, rec)
	}
	s.nodes = append(s.nodes, node{kind: record.TypeRecall})
	delete(s.outdated, t)
	if len(s.outdated) == 0 {
		s.outdated = nil // as a snapshot loads it, so both give the same state
	}
	return nil
}

// recallCause says which RECALL record removed a target, and because of
// which lot or memory.
type recallCause struct {
	recall, cause ID
}

// noteCause remembers why target was recalled by RECALL id. The first
// recall with a cause wins: it is the one that removed the target, and a
// later one (a Strict after a Fair) does not change why.
func (s *state) noteCause(id, target, cause ID) {
	if cause == 0 {
		return
	}
	if _, ok := s.causes[target]; ok {
		return
	}
	if s.causes == nil {
		s.causes = map[ID]recallCause{}
	}
	s.causes[target] = recallCause{recall: id, cause: cause}
}

type node struct {
	kind      record.Type
	dead      bool
	redacted  bool       // content erased from disk; fits in dead's padding
	role      Role       // memories only; fits in the padding too
	scope     uint32     // lots and memories: the id of their SCOPE record (0 = root); fits in the padding too
	legs      []leg      // memories only
	aliveLegs uint32     // legs with no dead parent; 0 means the memory is dead
	expires   uint32     // lots and memories: effective expiry, unix seconds, 0 = never; fits in aliveLegs' padding
	children  []childRef // memories that list this node in one of their legs
}

// maxScopeID is the largest SCOPE record id a node can point to (its 4
// spare bytes). An agent with 4 billion records is far beyond the target.
const maxScopeID = math.MaxUint32

// scopeNode is one scope. Its name is the SCOPE record's content, so an
// erase can remove it; the tree (parent, kind) stays.
type scopeNode struct {
	parent ID // 0 = the root
	kind   ScopeKind
	zone   ID     // the nearest tenant or shared scope at or above it; 0 = none
	name   string // "" once erased (or before setScopeNames)
}

type scopeKey struct {
	parent ID
	name   string
}

type leg struct {
	parents     []ID
	deadParents uint32 // the leg is alive while this is 0
}

// childRef says "memory child depends on me through its leg number leg".
// Keeping the leg number means a death updates exactly one counter.
type childRef struct {
	child ID
	leg   uint32
}

func (s *state) node(id ID) *node { return &s.nodes[id-1] }

// expiredAt reports whether n has expired at now (unix seconds). The state
// never reads the clock: live calls pass the time in, replay passes none.
func (n *node) expiredAt(now uint32) bool { return n.expires != 0 && n.expires <= now }

// isScope reports whether sc names a scope: 0 (the root) or a SCOPE record.
func (s *state) isScope(sc ID) bool {
	_, ok := s.scopes[sc]
	return sc == 0 || ok
}

// zone returns the tenant or shared scope that scope sc is in, 0 if none.
func (s *state) zone(sc ID) ID {
	if sc == 0 {
		return 0
	}
	return s.scopes[sc].zone
}

// mayDependOn reports whether something in zone z may have a parent in
// scope parent (ARCHITECTURE.md section 10, "option b"):
//   - anything may depend on a shared scope;
//   - only the same tenant may depend on a tenant: a tenant is a sink, so
//     recalling, erasing or expiring inside it never reaches outside it;
//   - a plain scope may only be depended on from plain scopes.
func (s *state) mayDependOn(z, parent ID) bool {
	pz := s.zone(parent)
	switch {
	case pz == 0:
		return z == 0
	case s.scopes[pz].kind == Shared:
		return true
	default:
		return z == pz
	}
}

// checkLinks checks that something in zone z may depend on every parent
// of legs, which checkParents has already accepted.
func (s *state) checkLinks(z ID, legs []Leg) error {
	for _, leg := range legs {
		for _, p := range leg {
			if sc := ID(s.node(p).scope); !s.mayDependOn(z, sc) {
				return fmt.Errorf("%w: parent %d is in scope %q", ErrScopeLink, p, s.path(sc))
			}
		}
	}
	return nil
}

// expiry returns a memory's effective expiry: its own, or earlier if every
// leg needs a parent that expires earlier. A memory lives while ANY leg
// does (as for a Fair recall), and a leg while ALL its parents do. Parents
// never change their expiry, so this is computed once. 0 means never.
func (s *state) expiry(own uint32, legs []Leg) uint32 {
	var legsEnd uint32 // when the last leg ends
	for i, leg := range legs {
		var legEnd uint32 // when this leg ends: its first parent to expire
		for _, p := range leg {
			legEnd = earlier(legEnd, s.node(p).expires)
		}
		legsEnd = laterLeg(i, legsEnd, legEnd)
	}
	return earlier(own, legsEnd)
}

// laterLeg folds leg number i, ending at legEnd, into legsEnd, the end of
// the legs before it: the later of the two, where 0 means never.
func laterLeg(i int, legsEnd, legEnd uint32) uint32 {
	if i == 0 || legEnd == 0 || (legsEnd != 0 && legEnd > legsEnd) {
		return legEnd
	}
	return legsEnd
}

// earlier returns the earlier of two expiries, where 0 means never.
func earlier(a, b uint32) uint32 {
	if a == 0 || (b != 0 && b < a) {
		return b
	}
	return a
}

// path returns scope sc's path, such as "customers/acme". An erased name
// shows as "#" and its SCOPE record's id.
func (s *state) path(sc ID) string {
	var names []string
	for sc != 0 {
		n := s.scopes[sc]
		name := n.name
		if name == "" {
			name = "#" + strconv.FormatUint(uint64(sc), 10)
		}
		names = append(names, name)
		sc = n.parent
	}
	slices.Reverse(names)
	return strings.Join(names, "/")
}

// findScope follows names down from the root as far as scopes exist, and
// returns the last scope found and how many names it used.
func (s *state) findScope(names []string) (ID, int) {
	var sc ID
	for i, name := range names {
		c, ok := s.names[scopeKey{sc, name}]
		if !ok {
			return sc, i
		}
		sc = c
	}
	return sc, len(names)
}

// inPlaces returns, by record id, which records are lots or memories in
// the scopes at paths or below them (anywhere, if all is set) that have
// not expired at now. Paths that do not exist match nothing. It looks at
// each scope once (walking up to the root, at most maxScopeDepth steps)
// and at each node once.
func (s *state) inPlaces(paths [][]string, all bool, now uint32) []bool {
	want := map[ID]bool{}
	for _, names := range paths {
		if sc, found := s.findScope(names); found == len(names) {
			want[sc] = true
		}
	}
	under := map[ID]bool{} // scope -> in or below a wanted one
	for sc := range s.scopes {
		for a := sc; a != 0; a = s.scopes[a].parent {
			if want[a] {
				under[sc] = true
				break
			}
		}
	}
	in := make([]bool, len(s.nodes)+1)
	for i := range s.nodes {
		n := &s.nodes[i]
		if (n.kind == record.TypeLot || n.kind == record.TypeMemory) && (all || n.scope != 0 && under[ID(n.scope)]) && !n.expiredAt(now) {
			in[i+1] = true
		}
	}
	return in
}

// scopePlan is what a write into a scope path must add first: the SCOPE
// records for the names that do not exist yet. Ids are known in advance
// because only holders of the ledger's write lock append to the main log,
// one batch at a time: the batch gets the next ids in order.
type scopePlan struct {
	scope   ID // the scope of the full path (planned or existing), 0 = root
	zone    ID // the zone the path is in; new scopes are plain, so it is the zone of the deepest existing one
	missing []newScope
}

type newScope struct {
	parent ID
	kind   ScopeKind
	name   string
}

// plan returns the plan for writing into the path names, whose last scope,
// if it must be created, gets kind last.
func (s *state) plan(names []string, last ScopeKind) (scopePlan, error) {
	sc, found := s.findScope(names)
	w := scopePlan{scope: sc, zone: s.zone(sc)}
	next := ID(len(s.nodes)) + 1
	for i, name := range names[found:] {
		k := Plain
		if found+i == len(names)-1 {
			k = last
		}
		w.missing = append(w.missing, newScope{parent: w.scope, kind: k, name: name})
		w.scope = next
		next++
	}
	if w.scope > maxScopeID {
		return scopePlan{}, fmt.Errorf("%w: no new scope after record %d", ErrBadArgument, uint64(maxScopeID))
	}
	return w, nil
}

// entries returns the log entries of the planned SCOPE records.
func (w scopePlan) entries() []logfile.Entry {
	var es []logfile.Entry
	for _, m := range w.missing {
		es = append(es, logfile.Entry{Type: record.TypeScope, Structure: encodeScope(m.parent, m.kind), Data: []byte(m.name)})
	}
	return es
}

// addScope adds SCOPE record id: a scope named name below scope parent.
// name is "" if it was erased.
func (s *state) addScope(id, parent ID, k ScopeKind, name string) error {
	if err := s.checkNext(id); err != nil {
		return err
	}
	if parent != 0 && s.isScope(parent) && !s.isLiveScope(parent) {
		return fmt.Errorf("%w: scope %d is inside erased scope %d", errMalformed, id, parent)
	}
	if err := s.newScope(id, parent, k, name); err != nil {
		return err
	}
	s.nodes = append(s.nodes, node{kind: record.TypeScope})
	return nil
}

// newScope adds the scope of SCOPE record id to the scope maps (not to
// nodes: a snapshot builds those itself).
func (s *state) newScope(id, parent ID, k ScopeKind, name string) error {
	if !s.isScope(parent) {
		return fmt.Errorf("%w: scope %d has parent %d, which is not a scope", errMalformed, id, parent)
	}
	if id > maxScopeID {
		return fmt.Errorf("%w: scope %d is past record %d", errMalformed, id, uint64(maxScopeID))
	}
	zone := s.zone(parent)
	if k != Plain && zone != 0 {
		return fmt.Errorf("%w: scope %d: a tenant or shared scope cannot be inside another one", errMalformed, id)
	}
	if name != "" {
		if err := checkScopeName(name); err != nil {
			return fmt.Errorf("%w: scope %d: %v", errMalformed, id, err)
		}
		if _, dup := s.names[scopeKey{parent, name}]; dup {
			return fmt.Errorf("%w: scope %d: %q already exists there", errMalformed, id, name)
		}
	}
	if s.scopes == nil {
		s.scopes = map[ID]scopeNode{}
		s.names = map[scopeKey]ID{}
	}
	if k != Plain {
		zone = id
	}
	s.scopes[id] = scopeNode{parent: parent, kind: k, zone: zone, name: name}
	if name != "" {
		s.names[scopeKey{parent, name}] = id
	}
	return nil
}

// setScopeNames gives the scopes their names, read back from their SCOPE
// records (read), after a snapshot (which holds no names) was loaded. It
// also checks that each record says what the snapshot said: a SCOPE with
// the same parent and kind, erased exactly when the snapshot says so. Two
// live scopes with the same name in the same place mean the files are
// damaged or forged.
func (s *state) setScopeNames(read func(rec ID) (*record.Record, error)) error {
	clear(s.names)
	for id, sc := range s.scopes {
		r, err := read(id)
		if err != nil {
			return err
		}
		if r.Type != record.TypeScope {
			return fmt.Errorf("%w: record %d is not a SCOPE record", errMalformed, id)
		}
		parent, k, err := decodeScope(r.Structure, id)
		if err != nil {
			return err
		}
		if parent != sc.parent || k != sc.kind || r.Redacted() != s.node(id).redacted {
			return fmt.Errorf("%w: scope %d differs from its record", errMalformed, id)
		}
		sc.name = ""
		if !s.node(id).dead { // erased, maybe before its content was
			sc.name = string(r.Data())
		}
		s.scopes[id] = sc
		if sc.name == "" {
			continue
		}
		if err := checkScopeName(sc.name); err != nil {
			return fmt.Errorf("%w: scope %d: %v", errMalformed, id, err)
		}
		key := scopeKey{sc.parent, sc.name}
		if _, dup := s.names[key]; dup {
			return fmt.Errorf("%w: scope %d: %q already exists there", errMalformed, id, sc.name)
		}
		s.names[key] = id
	}
	return nil
}

// isLotOrMemory reports whether id names an existing lot or memory, the only
// things that can be parents, recalled, or read.
func (s *state) isLotOrMemory(id ID) bool {
	if id == 0 || id > ID(len(s.nodes)) {
		return false
	}
	k := s.node(id).kind
	return k == record.TypeLot || k == record.TypeMemory
}

// checkCause checks the cause of a recall of target that would remove
// would: a lot or memory other than target, alive (and not expired at now)
// and not removed by the recall itself, since a cause that dies with what it
// explains would explain nothing. 0 means no cause.
func (s *state) checkCause(cause, target ID, would []ID, now uint32) error {
	switch {
	case cause == 0:
		return nil
	case cause == target:
		return fmt.Errorf("%w: %d cannot be the cause of its own recall", ErrBadArgument, cause)
	case !s.isLotOrMemory(cause):
		return fmt.Errorf("%w: cause %d is not a lot or memory", ErrUnknownID, cause)
	case s.node(cause).dead || s.node(cause).expiredAt(now):
		return fmt.Errorf("%w: cause %d", ErrDeadParent, cause)
	case slices.Contains(would, cause):
		return fmt.Errorf("%w: cause %d would be removed by this recall", ErrBadArgument, cause)
	}
	return nil
}

// checkParents enforces Remember's rules on legs canonicalLegs has already
// shaped: every parent is an existing lot or memory, alive, and not
// expired at now (0 for replay, which never looks at the clock: an expiry
// only becomes permanent through a RECALL record).
func (s *state) checkParents(legs []Leg, now uint32) error {
	for _, leg := range legs {
		for _, p := range leg {
			if !s.isLotOrMemory(p) {
				return fmt.Errorf("%w: parent %d is not a lot or memory", ErrUnknownID, p)
			}
			if s.node(p).dead {
				return fmt.Errorf("%w: parent %d", ErrDeadParent, p)
			}
			if now != 0 && s.node(p).expiredAt(now) {
				return fmt.Errorf("%w: parent %d has expired", ErrDeadParent, p)
			}
		}
	}
	return nil
}

// checkNext guards against the state and the log disagreeing about ids,
// which would be a bug: the log assigns ids, the state mirrors them.
func (s *state) checkNext(id ID) error {
	if want := ID(len(s.nodes)) + 1; id != want {
		return fmt.Errorf("ledger: state expected id %d, log gave %d", want, id)
	}
	return nil
}

func (s *state) addLot(id ID, pl place) error {
	if err := s.checkNext(id); err != nil {
		return err
	}
	if pl.scope != 0 && !s.isLiveScope(pl.scope) {
		return fmt.Errorf("%w: lot %d is in %d, which is not a scope (or was erased)", errMalformed, id, pl.scope)
	}
	s.nodes = append(s.nodes, node{kind: record.TypeLot, scope: uint32(pl.scope), expires: pl.expires})
	s.expiring = s.expiring || pl.expires != 0
	return nil
}

// addMemory adds memory id with legs whose parents checkParents and
// checkLinks accepted, so every leg starts alive. It also gives each
// parent a link back to the new memory, so a recall can walk down from
// parent to child.
func (s *state) addMemory(id ID, pl place, r Role, legs []Leg) error {
	if err := s.checkNext(id); err != nil {
		return err
	}
	if pl.scope != 0 && !s.isLiveScope(pl.scope) {
		return fmt.Errorf("%w: memory %d is in %d, which is not a scope (or was erased)", errMalformed, id, pl.scope)
	}
	n := node{kind: record.TypeMemory, role: r, scope: uint32(pl.scope), legs: make([]leg, len(legs)), aliveLegs: uint32(len(legs)),
		expires: s.expiry(pl.expires, legs)}
	s.expiring = s.expiring || n.expires != 0
	for i, ps := range legs {
		n.legs[i] = leg{parents: ps}
		for _, p := range ps {
			parent := s.node(p)
			parent.children = append(parent.children, childRef{child: id, leg: uint32(i)})
		}
	}
	s.nodes = append(s.nodes, n)
	return nil
}

// recall records RECALL id against target and returns the memories that
// died because of it, in id order.
//
// The walk goes down the child links with a queue, a to-do list of nodes
// still to visit (breadth-first search). Recursion would instead keep one
// waiting function call per level of depth; Go allows deep recursion (up to
// 1 GB of stack), but the queue has no depth limit at all and shows exactly
// what is left to do (iterative, never recursion). Its
// work is proportional to the nodes it reaches, never the whole ledger.
func (s *state) recall(id, target ID, m Mode) ([]ID, error) {
	if err := s.checkNext(id); err != nil {
		return nil, err
	}
	s.nodes = append(s.nodes, node{kind: record.TypeRecall})
	removed := s.kill(target, m, nil)
	slices.Sort(removed)
	return removed, nil
}

// kill kills target and what depends on it, as a recall in mode m does,
// and adds the memories that died to removed.
func (s *state) kill(target ID, m Mode, removed []ID) []ID {
	t := s.node(target)
	if m == Fair && t.dead {
		return removed // its death already reached its children
	}
	if !t.dead {
		removed = s.die(target, removed)
	}

	// Fair: a child dies only when its last leg dies.
	// Strict: every descendant dies. Strict must also walk THROUGH nodes that
	// are already dead: an earlier Fair recall may have killed a node while
	// one of its children survived on another leg, and that child still has
	// the target in its ancestry.
	queue := []ID{target}
	var visited map[ID]bool
	if m == Strict {
		visited = map[ID]bool{target: true}
	}
	for len(queue) > 0 {
		x := queue[0]
		queue = queue[1:]
		for _, ref := range s.node(x).children {
			c := s.node(ref.child)
			switch {
			case m == Fair:
				if !c.dead && c.aliveLegs == 0 {
					removed = s.die(ref.child, removed)
					queue = append(queue, ref.child)
				}
			case !visited[ref.child]:
				visited[ref.child] = true
				if !c.dead {
					removed = s.die(ref.child, removed)
				}
				queue = append(queue, ref.child)
			}
		}
	}
	return removed
}

// eraseScope records RECALL id against scope sc: every lot and memory in
// sc or below it dies (a Fair recall of each, in id order), and so do sc
// and the scopes below it, whose names leave the name map at once (their
// records' content is erased with the rest). It returns the memories that
// died, in id order. Its work is one pass over the nodes: a scope keeps
// no list of its members.
func (s *state) eraseScope(id, sc ID) ([]ID, error) {
	if err := s.checkNext(id); err != nil {
		return nil, err
	}
	s.nodes = append(s.nodes, node{kind: record.TypeRecall})
	under := s.below(sc)
	var removed []ID
	for i := range s.nodes {
		n := &s.nodes[i]
		if (n.kind == record.TypeLot || n.kind == record.TypeMemory) && n.scope != 0 && under[ID(n.scope)] {
			removed = s.kill(ID(i+1), Fair, removed)
		}
	}
	for c := range under {
		n := s.scopes[c]
		if n.name != "" {
			delete(s.names, scopeKey{n.parent, n.name})
		}
		n.name = ""
		s.scopes[c] = n
		s.node(c).dead = true
	}
	s.eraseTargets = append(s.eraseTargets, sc)
	slices.Sort(removed)
	return removed, nil
}

// below returns scope sc and every scope below it.
func (s *state) below(sc ID) map[ID]bool {
	under := map[ID]bool{}
	for c := range s.scopes {
		for a := c; a != 0; a = s.scopes[a].parent {
			if a == sc {
				under[c] = true
				break
			}
		}
	}
	return under
}

// isLiveScope reports whether sc names a scope that has not been erased.
func (s *state) isLiveScope(sc ID) bool {
	_, ok := s.scopes[sc]
	return ok && !s.node(sc).dead
}

// wouldRemove returns what recall(target, m) would remove now, in id
// order, without changing anything: a preview, so a person can be asked
// before an erase. It walks like recall, but keeps the deaths and dead legs
// it imagines in maps on the side instead of in the nodes, so its work is
// still proportional to the nodes it reaches.
func (s *state) wouldRemove(target ID, m Mode) []ID {
	t := s.node(target)
	if m == Fair && t.dead {
		return nil
	}
	dead := map[ID]bool{}
	legDead := map[childRef]bool{}
	lostLegs := map[ID]uint32{}
	var removed []ID
	die := func(id ID) { // like s.die, on the maps
		dead[id] = true
		if s.node(id).kind == record.TypeMemory {
			removed = append(removed, id)
		}
		for _, ref := range s.node(id).children {
			if s.node(ref.child).legs[ref.leg].deadParents == 0 && !legDead[ref] {
				legDead[ref] = true
				lostLegs[ref.child]++
			}
		}
	}
	isDead := func(id ID) bool { return s.node(id).dead || dead[id] }
	if !t.dead {
		die(target)
	}
	queue := []ID{target}
	visited := map[ID]bool{target: true}
	for len(queue) > 0 {
		x := queue[0]
		queue = queue[1:]
		for _, ref := range s.node(x).children {
			c := ref.child
			switch {
			case m == Fair:
				if !isDead(c) && s.node(c).aliveLegs == lostLegs[c] {
					die(c)
					queue = append(queue, c)
				}
			case !visited[c]:
				visited[c] = true
				if !isDead(c) {
					die(c)
				}
				queue = append(queue, c)
			}
		}
	}
	slices.Sort(removed)
	return removed
}

// die marks id dead and tells each child that one of its legs lost a
// parent. A leg dies when its first parent dies (0 -> 1), and each leg
// lists a parent at most once, so every leg is counted dead exactly once.
// Counters are updated in both modes so that later recalls stay correct.
func (s *state) die(id ID, removed []ID) []ID {
	n := s.node(id)
	n.dead = true
	if n.kind == record.TypeMemory {
		removed = append(removed, id)
	}
	for _, ref := range n.children {
		c := s.node(ref.child)
		l := &c.legs[ref.leg]
		l.deadParents++
		if l.deadParents == 1 {
			c.aliveLegs--
		}
	}
	return removed
}

// eraseSet returns what erasing target removes: the target and
// every dead lot or memory below it, through any leg, whose content is
// still on disk. Memories below it that are still ALIVE keep their content:
// another source still backs them. The walk passes through alive nodes too,
// because a dead memory can sit below an alive one.
func (s *state) eraseSet(target ID) []ID {
	var ids []ID
	if !s.node(target).redacted {
		ids = append(ids, target)
	}
	visited := map[ID]bool{target: true}
	queue := []ID{target}
	for len(queue) > 0 {
		x := queue[0]
		queue = queue[1:]
		for _, ref := range s.node(x).children {
			if visited[ref.child] {
				continue
			}
			visited[ref.child] = true
			if c := s.node(ref.child); c.dead && !c.redacted {
				ids = append(ids, ref.child)
			}
			queue = append(queue, ref.child)
		}
	}
	slices.Sort(ids)
	return ids
}

// pendingErase returns what every Erase recall should have removed but is
// still on disk: the rest of an erase that a crash interrupted. It is one
// pass in id order (parents always come first), so it costs the same
// whatever the number of erase recalls.
func (s *state) pendingErase() []ID {
	if len(s.eraseTargets) == 0 {
		return nil
	}
	below := make([]bool, len(s.nodes)+1) // below[id]: id is an erase target or descends from one
	for _, t := range s.eraseTargets {
		below[t] = true
	}
	var ids []ID
	for i := range s.nodes {
		id, n := ID(i+1), &s.nodes[i]
		if n.kind == record.TypeRecall {
			continue
		}
		if n.kind == record.TypeScope {
			// Erased scopes are dead; so are the scopes below them,
			// which are not erase targets themselves.
			if n.dead && !n.redacted {
				ids = append(ids, id)
			}
			continue
		}
		if n.scope != 0 && s.node(ID(n.scope)).dead {
			below[id] = true // in an erased scope
		}
		for _, l := range n.legs {
			for _, p := range l.parents {
				below[id] = below[id] || below[p]
			}
		}
		if below[id] && n.dead && !n.redacted {
			ids = append(ids, id)
		}
	}
	return ids
}

// deadWithContent returns every dead lot or memory whose content is still
// on disk: what Compact erases.
func (s *state) deadWithContent() []ID {
	var ids []ID
	for i, n := range s.nodes {
		if n.kind != record.TypeRecall && n.dead && !n.redacted {
			ids = append(ids, ID(i+1))
		}
	}
	return ids
}

func (s *state) markRedacted(ids []ID) {
	for _, id := range ids {
		s.node(id).redacted = true
	}
}

// apply replays one record from the log into the state. Anything the live
// API would have refused means the log is damaged or forged.
func (s *state) apply(r *record.Record) error {
	id := ID(r.ID)
	switch r.Type {
	case record.TypeLot:
		pl, _, err := decodeLot(r.Structure, id)
		if err != nil {
			return err
		}
		if err := s.addLot(id, pl); err != nil {
			return err
		}
		s.node(id).redacted = r.Redacted()
		return nil

	case record.TypeMemory:
		pl, role, legs, err := decodeMemory(r.Structure, id)
		if err != nil {
			return err
		}
		// Live writes check parents and append under one lock, so a valid
		// log never holds a memory whose parent was already dead, or one
		// in a scope that may not depend on it.
		if err := s.checkParents(legs, 0); err != nil {
			return fmt.Errorf("%w: memory %d: %v", errMalformed, id, err)
		}
		if pl.scope == 0 || s.isLiveScope(pl.scope) {
			if err := s.checkLinks(s.zone(pl.scope), legs); err != nil {
				return fmt.Errorf("%w: memory %d: %v", errMalformed, id, err)
			}
		}
		if err := s.addMemory(id, pl, role, legs); err != nil {
			return err
		}
		s.node(id).redacted = r.Redacted()
		return nil

	case record.TypeScope:
		parent, k, err := decodeScope(r.Structure, id)
		if err != nil {
			return err
		}
		if err := s.addScope(id, parent, k, string(r.Data())); err != nil {
			return err
		}
		s.node(id).redacted = r.Redacted()
		return nil

	case record.TypeRecall:
		target, m, reason, cause, err := decodeRecall(r.Structure, id)
		if err != nil {
			return err
		}
		if cause != 0 && !s.isLotOrMemory(cause) {
			return fmt.Errorf("%w: recall %d gives cause %d, not a lot or memory", errMalformed, id, cause)
		}
		if s.isLiveScope(target) {
			if m != Fair || reason != Erase || cause != 0 {
				return fmt.Errorf("%w: recall %d of scope %d is not a Fair erase", errMalformed, id, target)
			}
			_, err := s.eraseScope(id, target)
			return err
		}
		if reason == Outdated {
			if m != Fair || !s.isLotOrMemory(target) {
				return fmt.Errorf("%w: outdate %d of %d is not a Fair outdate of a memory", errMalformed, id, target)
			}
			return s.outdate(id, target, cause)
		}
		if s.outdateTarget(target) != 0 {
			if m != Fair || reason != Untrusted {
				return fmt.Errorf("%w: undo %d of outdate %d is not a Fair Untrusted recall", errMalformed, id, target)
			}
			return s.undoOutdate(id, target)
		}
		if !s.isLotOrMemory(target) {
			return fmt.Errorf("%w: recall %d targets %d, not a lot or memory", errMalformed, id, target)
		}
		if _, err = s.recall(id, target, m); err != nil {
			return err
		}
		s.noteCause(id, target, cause)
		if reason == Erase {
			s.eraseTargets = append(s.eraseTargets, target)
		}
		return nil

	case record.TypeVector:
		// Vectors live in an index's own log (vector.go). One here means
		// the files were mixed up or forged, and older versions would
		// refuse this log anyway.
		return fmt.Errorf("%w: record %d is a VECTOR record, which belongs in an index log", errMalformed, id)
	}
	return fmt.Errorf("%w: unknown record type %d", errMalformed, r.Type)
}
