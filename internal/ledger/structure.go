package ledger

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

// This file encodes the structural section of each record type: the part
// that redaction never removes, because replay needs it to rebuild the
// family tree. All integers are uvarints (small numbers take 1 byte).
//
//	LOT     place, then the source type text (1-255 bytes, UTF-8)
//	MEMORY  place, then role (1 byte), then legCount, then per leg:
//	        parentCount, parent ids (sorted)
//	        place = scope (id of a SCOPE record, 0 = root), then
//	        expires (unix seconds, 0 = never)
//	SCOPE   parent (id of a SCOPE record, 0 = root), kind (1 byte);
//	        its name is the record's content, so it can be erased
//	RECALL  target id, mode (1 byte), reason (1 byte)
//	VECTOR  target id: the lot or memory in the main log it describes,
//	        then 8 bytes: the start of that record's chain hash
//	        (written only to an index log, see vector.go)
//
// Decoding is strict: anything the encoder would never produce is refused,
// so every structure has exactly one valid encoding.

// errMalformed is wrapped by every decoding error here. Replay turns it into
// logfile.ErrCorrupt.
var errMalformed = errors.New("malformed structure")

const maxSourceType = 255

func checkSourceType(s string) error {
	if len(s) == 0 || len(s) > maxSourceType || !utf8.ValidString(s) {
		return fmt.Errorf("%w: source type must be 1-%d bytes of UTF-8, got %q", ErrBadArgument, maxSourceType, s)
	}
	return nil
}

// place is where a lot or memory lives and how long: its scope and its
// expiry. It is in the structural section, so it outlives an erase and
// the chain hash covers it.
type place struct {
	scope   ID     // the SCOPE record, 0 for the root scope
	expires uint32 // unix seconds, 0 = never (uint32 lasts until 2106)
}

func appendPlace(b []byte, p place) []byte {
	b = binary.AppendUvarint(b, uint64(p.scope))
	return binary.AppendUvarint(b, uint64(p.expires))
}

// place reads a place and checks what the bytes alone can prove: the
// scope is an earlier record. That it is a SCOPE is the state's job.
func (d *decoder) place(self ID) place {
	p := place{scope: ID(d.uvarint())}
	exp := d.uvarint()
	if d.err == nil && p.scope >= self {
		d.err = fmt.Errorf("%w: record %d is in scope %d, which is not before it", errMalformed, self, p.scope)
	}
	if d.err == nil && exp > math.MaxUint32 {
		d.err = fmt.Errorf("%w: expiry %d is past 2106", errMalformed, exp)
	}
	p.expires = uint32(exp)
	return p
}

func encodeLot(p place, sourceType string) []byte {
	return append(appendPlace(nil, p), sourceType...)
}

func decodeLot(b []byte, self ID) (place, string, error) {
	d := decoder{b: b}
	p := d.place(self)
	if d.err != nil {
		return place{}, "", d.err
	}
	s := string(d.b)
	if err := checkSourceType(s); err != nil {
		return place{}, "", fmt.Errorf("%w: %v", errMalformed, err)
	}
	return p, s, nil
}

// canonicalLegs checks the caller's legs and returns a copy with each leg's
// parents sorted. A leg needs ALL its parents, so their order means nothing;
// sorting gives one way to write each leg and makes duplicates sit next to
// each other.
func canonicalLegs(legs []Leg) ([]Leg, error) {
	if len(legs) == 0 {
		return nil, fmt.Errorf("%w: a memory needs at least one leg", ErrBadLegs)
	}
	out := make([]Leg, len(legs))
	seen := legSet{}
	for i, leg := range legs {
		if len(leg) == 0 {
			return nil, fmt.Errorf("%w: leg %d has no parents", ErrBadLegs, i)
		}
		leg = slices.Clone(leg)
		slices.Sort(leg)
		for j := 1; j < len(leg); j++ {
			if leg[j] == leg[j-1] {
				return nil, fmt.Errorf("%w: leg %d lists parent %d twice", ErrBadLegs, i, leg[j])
			}
		}
		if k, dup := seen.add(leg, i); dup {
			return nil, fmt.Errorf("%w: legs %d and %d are identical", ErrBadLegs, k, i)
		}
		out[i] = leg
	}
	return out, nil
}

// legSet finds identical legs in one pass. Comparing each leg with every
// earlier one took time that grew with the square of the leg count: one
// request with 200,000 legs held a CPU for 15 s, and replay paid it again on
// every open. The key is the leg's sorted parents as uvarints; uvarints are
// self-delimiting, so two legs share a key exactly when they are equal.
type legSet map[string]int

// add records leg as leg number i. If an identical leg was added before, it
// returns that leg's number and true instead.
func (s legSet) add(leg Leg, i int) (int, bool) {
	var key []byte
	for _, p := range leg {
		key = binary.AppendUvarint(key, uint64(p))
	}
	if k, ok := s[string(key)]; ok {
		return k, true
	}
	s[string(key)] = i
	return 0, false
}

// encodeMemory writes a memory's place, its role and the legs
// canonicalLegs has already checked.
func encodeMemory(p place, r Role, legs []Leg) []byte {
	return encodeLegs(append(appendPlace(nil, p), byte(r)), legs)
}

// encodeLegs appends legs alone; a snapshot stores them the same way.
func encodeLegs(b []byte, legs []Leg) []byte {
	b = binary.AppendUvarint(b, uint64(len(legs)))
	for _, leg := range legs {
		b = binary.AppendUvarint(b, uint64(len(leg)))
		for _, p := range leg {
			b = binary.AppendUvarint(b, uint64(p))
		}
	}
	return b
}

// decodeMemory reads the place, role and legs of memory self. Besides the
// shape, it checks what the bytes alone can prove: the role is known and
// every parent is a real id below self. Whether those parents exist and
// are alive is the state's job.
func decodeMemory(b []byte, self ID) (place, Role, []Leg, error) {
	d := decoder{b: b}
	p := d.place(self)
	r := Role(d.byte())
	if d.err == nil && !r.valid() {
		d.err = fmt.Errorf("%w: memory %d has unknown role %d", errMalformed, self, r)
	}
	legs, err := d.legs(self)
	return p, r, legs, err
}

// legs reads legs encoded by appendLegs, up to the end of d.
func (d *decoder) legs(self ID) ([]Leg, error) {
	nLegs := d.count()
	if d.err == nil && nLegs == 0 {
		return nil, fmt.Errorf("%w: memory with no legs", errMalformed)
	}
	legs := make([]Leg, 0, nLegs)
	seen := legSet{}
	for range nLegs {
		nParents := d.count()
		if d.err == nil && nParents == 0 {
			return nil, fmt.Errorf("%w: empty leg", errMalformed)
		}
		leg := make(Leg, 0, nParents)
		for range nParents {
			p := ID(d.uvarint())
			if d.err != nil {
				break
			}
			if p == 0 || p >= self {
				return nil, fmt.Errorf("%w: parent %d of memory %d must be between 1 and %d", errMalformed, p, self, self-1)
			}
			if len(leg) > 0 && p <= leg[len(leg)-1] {
				return nil, fmt.Errorf("%w: parents not sorted or repeated", errMalformed)
			}
			leg = append(leg, p)
		}
		if d.err == nil {
			if _, dup := seen.add(leg, len(legs)); dup {
				return nil, fmt.Errorf("%w: identical legs", errMalformed)
			}
		}
		legs = append(legs, leg)
	}
	if err := d.finish(); err != nil {
		return nil, err
	}
	return legs, nil
}

// ScopeKind says how a scope may be linked to (ARCHITECTURE.md section
// 10). It is fixed when the scope is created.
type ScopeKind uint8

const (
	Plain  ScopeKind = 1 // links freely with other plain scopes
	Tenant ScopeKind = 2 // nothing outside it may depend on what is inside it
	Shared ScopeKind = 3 // anyone may depend on it; it depends only on shared scopes
)

func (k ScopeKind) valid() bool { return k >= Plain && k <= Shared }

// Scope paths: segments separated by "/", root is "". The rules are
// strict on purpose: relaxing them later never breaks a stored log,
// tightening them would.
const (
	maxScopeName  = 64
	maxScopeDepth = 8
	maxScopePath  = 255
)

// checkScopeName checks one segment: 1-64 bytes of a-z, 0-9, ".", "_"
// and "-", and not "." or "..". Lowercase only, so "Acme" and "acme"
// can never become two scopes.
func checkScopeName(name string) error {
	if len(name) == 0 || len(name) > maxScopeName || name == "." || name == ".." {
		return fmt.Errorf("%w: scope name %q must be 1-%d characters and not \".\" or \"..\"", ErrBadArgument, name, maxScopeName)
	}
	for _, c := range []byte(name) {
		if !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '.' || c == '_' || c == '-') {
			return fmt.Errorf("%w: scope name %q may only hold a-z, 0-9, \".\", \"_\" and \"-\"", ErrBadArgument, name)
		}
	}
	return nil
}

// splitScope checks a scope path and returns its segments; the root
// scope "" has none.
func splitScope(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	if len(path) > maxScopePath {
		return nil, fmt.Errorf("%w: scope path is %d bytes, max %d", ErrBadArgument, len(path), maxScopePath)
	}
	names := strings.Split(path, "/")
	if len(names) > maxScopeDepth {
		return nil, fmt.Errorf("%w: scope path has %d levels, max %d", ErrBadArgument, len(names), maxScopeDepth)
	}
	for _, n := range names {
		if err := checkScopeName(n); err != nil {
			return nil, err
		}
	}
	return names, nil
}

func encodeScope(parent ID, k ScopeKind) []byte {
	return append(binary.AppendUvarint(nil, uint64(parent)), byte(k))
}

func decodeScope(b []byte, self ID) (ID, ScopeKind, error) {
	d := decoder{b: b}
	parent := ID(d.uvarint())
	k := ScopeKind(d.byte())
	if err := d.finish(); err != nil {
		return 0, 0, err
	}
	if parent >= self {
		return 0, 0, fmt.Errorf("%w: scope %d has parent %d, which is not before it", errMalformed, self, parent)
	}
	if !k.valid() {
		return 0, 0, fmt.Errorf("%w: scope %d has kind %d", errMalformed, self, k)
	}
	return parent, k, nil
}

// encodeRecall encodes a RECALL record's structure: target, mode, reason,
// and cause, the lot or memory that showed the target was wrong (0 = none).
// It is structure, so an erase never removes it: "3 was recalled because
// of 12" stays readable for good, even once both texts are gone.
// The cause is written only when there is one: v0.6.0 wrote RECALL records
// without the field, and they must still read the same (as "no cause").
func encodeRecall(target ID, m Mode, r Reason, cause ID) []byte {
	b := binary.AppendUvarint(nil, uint64(target))
	b = append(b, byte(m), byte(r))
	if cause == 0 {
		return b
	}
	return binary.AppendUvarint(b, uint64(cause))
}

func decodeRecall(b []byte, self ID) (target ID, m Mode, r Reason, cause ID, err error) {
	d := decoder{b: b}
	target = ID(d.uvarint())
	m = Mode(d.byte())
	r = Reason(d.byte())
	// No bytes left: no cause (how v0.6.0 wrote every RECALL). A cause
	// written as 0 is refused, so each recall has one encoding only.
	if len(d.b) > 0 {
		if cause = ID(d.uvarint()); cause == 0 && d.err == nil {
			d.err = fmt.Errorf("%w: recall cause written as 0", errMalformed)
		}
	}
	if err := d.finish(); err != nil {
		return 0, 0, 0, 0, err
	}
	if target == 0 || target >= self {
		return 0, 0, 0, 0, fmt.Errorf("%w: recall %d targets id %d", errMalformed, self, target)
	}
	if !m.valid() || !r.valid() {
		return 0, 0, 0, 0, fmt.Errorf("%w: mode %d, reason %d", errMalformed, m, r)
	}
	if cause >= self || cause == target {
		return 0, 0, 0, 0, fmt.Errorf("%w: recall %d gives cause %d", errMalformed, self, cause)
	}
	return target, m, r, cause, nil
}

// tagSize is how much of the target's chain hash a VECTOR record keeps.
// The id alone names a record only within one history: if the main log is
// restored from an older copy, the next lot gets the same id as a lost one,
// and an id-only vector would quietly describe it. The chain hash is
// different for every record of every history, so a vector whose tag does
// not match was written against other files. Eight bytes are plenty to
// catch a mix-up; this is a consistency check, not a defence against
// someone who can rewrite the files (see THREAT_MODEL.md).
const tagSize = 8

func encodeVector(target ID, tag [tagSize]byte) []byte {
	return append(binary.AppendUvarint(nil, uint64(target)), tag[:]...)
}

// decodeVector reads a VECTOR record's target and tag. Both are checked
// against the main log when the index is loaded.
func decodeVector(b []byte) (ID, [tagSize]byte, error) {
	d := decoder{b: b}
	target := ID(d.uvarint())
	var tag [tagSize]byte
	copy(tag[:], d.fixed(tagSize))
	if err := d.finish(); err != nil {
		return 0, tag, err
	}
	if target == 0 {
		return 0, tag, fmt.Errorf("%w: vector for id 0", errMalformed)
	}
	return target, tag, nil
}

// decoder reads uvarints and bytes from b and remembers the first error, so
// the decode functions above read like a list of fields instead of an error
// check after every one.
type decoder struct {
	b   []byte
	err error
}

func (d *decoder) uvarint() uint64 {
	if d.err != nil {
		return 0
	}
	v, n := binary.Uvarint(d.b)
	// binary.Uvarint also accepts longer encodings of a number (padded with
	// 0x80 bytes); refusing them keeps one valid encoding per structure.
	if n <= 0 || n != uvarintLen(v) {
		d.err = fmt.Errorf("%w: bad uvarint", errMalformed)
		return 0
	}
	d.b = d.b[n:]
	return v
}

// uvarintLen is how many bytes binary.AppendUvarint uses for v.
func uvarintLen(v uint64) int {
	n := 1
	for v >= 0x80 {
		v >>= 7
		n++
	}
	return n
}

// count reads a number of items that follow. Each item takes at least one
// byte, so a count larger than the bytes left is damage. Checking it before
// allocating stops a damaged count from asking for gigabytes.
func (d *decoder) count() int {
	n := d.uvarint()
	if d.err == nil && n > uint64(len(d.b)) {
		d.err = fmt.Errorf("%w: count %d with only %d bytes left", errMalformed, n, len(d.b))
	}
	if d.err != nil {
		return 0
	}
	return int(n)
}

func (d *decoder) byte() byte {
	if d.err != nil {
		return 0
	}
	if len(d.b) == 0 {
		d.err = fmt.Errorf("%w: ended early", errMalformed)
		return 0
	}
	c := d.b[0]
	d.b = d.b[1:]
	return c
}

// fixed reads exactly n bytes.
func (d *decoder) fixed(n int) []byte {
	if d.err == nil && len(d.b) < n {
		d.err = fmt.Errorf("%w: ended early", errMalformed)
	}
	if d.err != nil {
		return nil
	}
	b := d.b[:n]
	d.b = d.b[n:]
	return b
}

// finish reports the first error, or trailing bytes nobody asked for.
func (d *decoder) finish() error {
	if d.err == nil && len(d.b) > 0 {
		d.err = fmt.Errorf("%w: %d trailing bytes", errMalformed, len(d.b))
	}
	return d.err
}
