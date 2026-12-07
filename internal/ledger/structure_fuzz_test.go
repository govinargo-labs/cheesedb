package ledger

import (
	"bytes"
	"testing"
)

// FuzzDecodeStructure feeds random structural sections to every decoder of
// the main log's record types. None may panic, and whatever one accepts
// must encode back to exactly the same bytes: one valid encoding per
// record, so a forged variant cannot pass as the same record.
func FuzzDecodeStructure(f *testing.F) {
	f.Add(encodeLot(place{scope: 3, expires: 1_900_000_000}, "email"), uint64(9))
	f.Add(encodeMemory(place{}, RoleSummary, []Leg{{1, 2}, {4}}), uint64(9))
	f.Add(encodeScope(2, Tenant), uint64(9))
	f.Add(encodeRecall(5, Fair, Erase, 0), uint64(9))
	f.Add(encodeRecall(5, Fair, Erase, 7), uint64(9))
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01}, uint64(9))
	f.Fuzz(func(t *testing.T, b []byte, self uint64) {
		id := ID(self%1_000_000 + 1)
		if p, st, err := decodeLot(b, id); err == nil && !bytes.Equal(encodeLot(p, st), b) {
			t.Errorf("lot %x decodes but encodes to %x", b, encodeLot(p, st))
		}
		if p, r, legs, err := decodeMemory(b, id); err == nil && !bytes.Equal(encodeMemory(p, r, legs), b) {
			t.Errorf("memory %x decodes but encodes to %x", b, encodeMemory(p, r, legs))
		}
		if parent, k, err := decodeScope(b, id); err == nil && !bytes.Equal(encodeScope(parent, k), b) {
			t.Errorf("scope %x decodes but encodes to %x", b, encodeScope(parent, k))
		}
		if target, m, r, cause, err := decodeRecall(b, id); err == nil && !bytes.Equal(encodeRecall(target, m, r, cause), b) {
			t.Errorf("recall %x decodes but encodes to %x", b, encodeRecall(target, m, r, cause))
		}
		decodeVector(b) // must not panic
	})
}
