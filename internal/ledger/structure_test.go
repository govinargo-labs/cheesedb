package ledger

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"
)

// uv builds raw structural bytes from numbers, so tests can write things
// the encoder never would.
func uv(nums ...uint64) []byte {
	var b []byte
	for _, n := range nums {
		b = binary.AppendUvarint(b, n)
	}
	return b
}

func TestStructureRoundTrip(t *testing.T) {
	pl := place{scope: 7, expires: 1_798_761_600}
	if p, s, err := decodeLot(encodeLot(pl, "web_page"), 9); err != nil || s != "web_page" || p != pl {
		t.Errorf("lot: got %+v %q, %v", p, s, err)
	}

	legs := []Leg{{1}, {2, 300}, {5, 7, 1_000_000}}
	if p, r, got, err := decodeMemory(encodeMemory(pl, RoleSummary, legs), 2_000_000); err != nil || !reflect.DeepEqual(got, legs) || p != pl || r != RoleSummary {
		t.Errorf("memory: got %+v %d %v, %v", p, r, got, err)
	}

	if parent, k, err := decodeScope(encodeScope(3, Tenant), 4); err != nil || parent != 3 || k != Tenant {
		t.Errorf("scope: got %d %d, %v", parent, k, err)
	}

	target, m, r, cause, err := decodeRecall(encodeRecall(42, Strict, Erase, 7), 50)
	if err != nil || target != 42 || m != Strict || r != Erase || cause != 7 {
		t.Errorf("recall: got %d %d %d cause %d, %v", target, m, r, cause, err)
	}

	tag := [tagSize]byte{1, 2, 3, 4, 5, 6, 7, 8}
	if got, gotTag, err := decodeVector(encodeVector(1_000_000, tag)); err != nil || got != 1_000_000 || gotTag != tag {
		t.Errorf("vector: got %d %x, %v", got, gotTag, err)
	}
}

// TestCanonicalLegs: parents are sorted inside each leg, and the duplicate
// rules are enforced, whatever order the caller used.
func TestCanonicalLegs(t *testing.T) {
	got, err := canonicalLegs([]Leg{{5, 2}, {3}})
	if err != nil || !reflect.DeepEqual(got, []Leg{{2, 5}, {3}}) {
		t.Fatalf("got %v, %v; want [[2 5] [3]]", got, err)
	}

	for name, legs := range map[string][]Leg{
		"no legs":                         nil,
		"empty leg":                       {{1}, {}},
		"parent twice in a leg":           {{1, 2, 1}},
		"identical legs":                  {{1, 2}, {3}, {1, 2}},
		"identical legs in another order": {{1, 2}, {2, 1}},
	} {
		if _, err := canonicalLegs(legs); !errors.Is(err, ErrBadLegs) {
			t.Errorf("%s: got %v, want ErrBadLegs", name, err)
		}
	}
}

// TestManyLegsAreQuick: finding identical legs must not compare every leg
// with every other one. 200,000 legs used to take about 15 s to write and
// as long again to replay; any token holder could send that in one request.
// The time limit is far above what the one-pass check needs, even under
// -race, and far below what the old check took.
func TestManyLegsAreQuick(t *testing.T) {
	const n = 200_000
	const first = 1000 // the one-parent legs start here, above the ids below
	legs := make([]Leg, n)
	for i := range legs {
		legs[i] = Leg{ID(first + i)}
	}
	// Legs that are not equal but whose parents run together must not be
	// mistaken for each other: [1 2] is not [1] and [2], and 300 is two bytes.
	legs[0], legs[1], legs[2], legs[3], legs[4] = Leg{1, 2}, Leg{1}, Leg{2}, Leg{1, 300}, Leg{300}

	start := time.Now()
	canon, err := canonicalLegs(legs)
	if err != nil {
		t.Fatalf("canonicalLegs: %v", err)
	}
	_, _, got, err := decodeMemory(encodeMemory(place{}, RoleMemory, canon), first+n)
	if err != nil {
		t.Fatalf("decodeMemory: %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("%d legs took %v to check, encode and decode", n, took)
	}
	if !reflect.DeepEqual(got, canon) {
		t.Fatal("decoded legs differ from the encoded ones")
	}

	// A copy of the very first leg, at the very end, is still caught.
	legs = append(legs, Leg{2, 1})
	if _, err := canonicalLegs(legs); !errors.Is(err, ErrBadLegs) || !strings.Contains(err.Error(), fmt.Sprintf("legs 0 and %d", n)) {
		t.Errorf("identical first and last leg: got %v, want ErrBadLegs naming legs 0 and %d", err, n)
	}
}

// TestDecodeRejectsMalformed: every shape the encoder cannot produce is
// refused, so a damaged or forged structure never reaches the state.
func TestDecodeRejectsMalformed(t *testing.T) {
	const self = 10
	memory := map[string][]byte{
		"empty":                 nil,
		"zero legs":             uv(0),
		"empty leg":             uv(1, 0),
		"parent 0":              uv(1, 1, 0),
		"parent = own id":       uv(1, 1, self),
		"parent above own id":   uv(1, 1, self+5),
		"parents unsorted":      uv(1, 2, 5, 3),
		"parent repeated":       uv(1, 2, 3, 3),
		"identical legs":        uv(2, 1, 4, 1, 4),
		"trailing byte":         append(uv(1, 1, 4), 0),
		"count past the end":    uv(1_000_000),
		"cut inside a leg":      uv(1, 3, 2, 4),
		"truncated uvarint":     {0x80},
		"legs count claims two": uv(2, 1, 4),
	}
	whole := map[string][]byte{ // these set the place and role themselves
		"scope = own id":   append(uv(self, 0, 0), uv(1, 1, 4)...),
		"expiry past 2106": append(uv(0, 1<<32, 0), uv(1, 1, 4)...),
		"unknown role":     append(uv(0, 0, 2), uv(1, 1, 4)...),
		"no role":          uv(0, 0),
		"no place":         nil,
	}
	for name, b := range memory {
		memory[name] = append(uv(0, 0, 0), b...) // a valid place and role first, so only the legs are wrong
	}
	maps.Copy(memory, whole)
	for name, b := range memory {
		if _, _, _, err := decodeMemory(b, self); !errors.Is(err, errMalformed) {
			t.Errorf("memory %s: got %v, want errMalformed", name, err)
		}
	}

	recall := map[string][]byte{
		"empty":           nil,
		"target 0":        append(uv(0), byte(Fair), byte(Untrusted), 0),
		"target = own id": append(uv(self), byte(Fair), byte(Untrusted), 0),
		"mode 0":          append(uv(3), 0, byte(Untrusted), 0),
		"reason 9":        append(uv(3), byte(Fair), 9, 0),
		"no reason":       append(uv(3), byte(Fair)),
		"cause as 0":      append(uv(3), byte(Fair), byte(Untrusted), 0),
		"cause = target":  append(append(uv(3), byte(Fair), byte(Untrusted)), uv(3)...),
		"cause = own id":  append(append(uv(3), byte(Fair), byte(Untrusted)), uv(self)...),
		"cause after":     append(append(uv(3), byte(Fair), byte(Untrusted)), uv(self+1)...),
		"trailing byte":   append(uv(3), byte(Fair), byte(Untrusted), 2, 0),
	}
	for name, b := range recall {
		if _, _, _, _, err := decodeRecall(b, self); !errors.Is(err, errMalformed) {
			t.Errorf("recall %s: got %v, want errMalformed", name, err)
		}
	}

	tag := make([]byte, tagSize)
	vector := map[string][]byte{
		"empty":             nil,
		"target 0":          append(uv(0), tag...),
		"no tag":            uv(3),
		"short tag":         append(uv(3), tag[1:]...),
		"trailing byte":     append(append(uv(3), tag...), 0),
		"truncated uvarint": {0x80},
	}
	for name, b := range vector {
		if _, _, err := decodeVector(b); !errors.Is(err, errMalformed) {
			t.Errorf("vector %s: got %v, want errMalformed", name, err)
		}
	}

	for _, s := range []string{"", strings.Repeat("x", 256), "\xff"} {
		if _, _, err := decodeLot(append(uv(0, 0), s...), self); !errors.Is(err, errMalformed) {
			t.Errorf("lot %q: got %v, want errMalformed", s, err)
		}
	}
	if _, _, err := decodeLot(append(uv(self, 0), "x"...), self); !errors.Is(err, errMalformed) {
		t.Errorf("lot in its own scope: got %v, want errMalformed", err)
	}

	scope := map[string][]byte{
		"empty":            nil,
		"no kind":          uv(0),
		"kind 0":           append(uv(0), 0),
		"kind 4":           append(uv(0), 4),
		"parent = own id":  append(uv(self), byte(Plain)),
		"trailing byte":    append(uv(0), byte(Plain), 0),
		"truncated parent": {0x80},
	}
	for name, b := range scope {
		if _, _, err := decodeScope(b, self); !errors.Is(err, errMalformed) {
			t.Errorf("scope %s: got %v, want errMalformed", name, err)
		}
	}
}

// TestOverlongUvarintRefused: 1 can also be written 0x81 0x00 (a padded
// uvarint), which binary.Uvarint accepts; the decoders do not, so every
// structure has exactly one valid encoding.
func TestOverlongUvarintRefused(t *testing.T) {
	if _, _, _, _, err := decodeRecall([]byte{0x81, 0x00, byte(Fair), byte(Untrusted), 0}, 5); !errors.Is(err, errMalformed) {
		t.Fatalf("got %v, want errMalformed", err)
	}
	if _, _, _, _, err := decodeRecall([]byte{0x01, byte(Fair), byte(Untrusted), 0x82, 0x00}, 5); !errors.Is(err, errMalformed) {
		t.Fatalf("padded cause: got %v, want errMalformed", err)
	}
	if target, _, _, _, err := decodeRecall([]byte{0x01, byte(Fair), byte(Untrusted)}, 5); err != nil || target != 1 {
		t.Fatalf("the short form: %d, %v", target, err)
	}
}

// TestRecallWithoutCauseIsV060: v0.6.0 wrote RECALL structure as target,
// mode, reason, with no cause. Those records must still decode (cause 0), and
// a recall without a cause must still be written exactly that way, or a store
// made with v0.6.0 would be reported as corrupt.
func TestRecallWithoutCauseIsV060(t *testing.T) {
	v060 := append(binary.AppendUvarint(nil, 3), byte(Fair), byte(Erase))
	target, m, r, cause, err := decodeRecall(v060, 9)
	if err != nil || target != 3 || m != Fair || r != Erase || cause != 0 {
		t.Fatalf("v0.6.0 recall: %d %d %d %d %v", target, m, r, cause, err)
	}
	if got := encodeRecall(3, Fair, Erase, 0); !bytes.Equal(got, v060) {
		t.Fatalf("a recall with no cause is written as %x, v0.6.0 wrote %x", got, v060)
	}
	with := encodeRecall(3, Fair, Erase, 7)
	if _, _, _, cause, err := decodeRecall(with, 9); err != nil || cause != 7 {
		t.Fatalf("recall with cause 7: %d, %v", cause, err)
	}
}
