package logfile

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"testing"
	"time"

	"github.com/govinargo-labs/cheesedb/internal/record"
)

// setClock makes commit stamp records with the given times, one per call,
// repeating the last one, and restores the real clock after the test.
func setClock(t *testing.T, ms ...int64) {
	t.Helper()
	i := 0
	now = func() time.Time {
		v := ms[min(i, len(ms)-1)]
		i++
		return time.UnixMilli(v)
	}
	t.Cleanup(func() { now = time.Now })
}

// refreshCRC recomputes the crc of the one record in b after a test
// changed its bytes, as a forger would.
func refreshCRC(b []byte) {
	tab := crc32.MakeTable(crc32.Castagnoli)
	c := crc32.Update(0, tab, b[0:4])
	binary.LittleEndian.PutUint32(b[4:8], crc32.Update(c, tab, b[record.PrefixSize:]))
}

// TestWrittenIsStamped: each batch gets the clock's time, and a clock that
// steps back cannot make times go down, also across a reopen.
func TestWrittenIsStamped(t *testing.T) {
	setClock(t, 5_000, 3_000, 9_000, 1_000)
	dir := t.TempDir()
	writeLog(t, dir, Options{}, "A", "B", "C") // clock: 5000, 3000, 9000
	l, _, _ := mustOpen(t, dir, Options{})
	mustAppend(t, l, "D") // clock: 1000, after the reopen
	l.Close()
	l, _, recs := mustOpen(t, dir, Options{})
	defer l.Close()
	want := []int64{5_000, 5_000, 9_000, 9_000}
	for i, r := range recs {
		if r.Written != want[i] {
			t.Errorf("record %d written %d, want %d", r.ID, r.Written, want[i])
		}
	}
}

// TestWrittenGoingDownIsCorrupt: a record written before the one ahead of
// it means the log was reordered or forged. Its crc and chain are right,
// so only the time gives it away; Open and Verify both refuse it.
func TestWrittenGoingDownIsCorrupt(t *testing.T) {
	setClock(t, 9_000)
	dir := t.TempDir()
	offs := writeLog(t, dir, Options{}, "A")
	r, err := record.New(record.TypeLot, 2, readLast(t, dir, offs).ChainHash(), nil, []byte("B"))
	if err != nil {
		t.Fatal(err)
	}
	r.Written = 8_000
	b, err := record.Encode(r)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, segPath(dir, 1), append(readFile(t, segPath(dir, 1)), b...))
	if _, _, err := Open(dir, Options{}, nil); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Open: got %v, want ErrCorrupt", err)
	}
}

// readLast decodes the last record writeLog wrote.
func readLast(t *testing.T, dir string, offs []pos) *record.Record {
	t.Helper()
	last := offs[len(offs)-1]
	r, _, err := record.Decode(readFile(t, segPath(dir, int(last.seg)))[last.off:])
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestIntactBadRecordIsNotCut: a record at the end of the active segment
// whose crc matches but which this version cannot accept (here: a future
// format version) was written whole, so it is not a torn tail. Open
// refuses with ErrCorrupt and leaves the file as it was; it used to cut
// such a record, which would delete what a newer cheesedb wrote.
func TestIntactBadRecordIsNotCut(t *testing.T) {
	for name, edit := range map[string]func([]byte){
		"future version": func(b []byte) { b[8] = record.Version + 1 },
		"unknown type":   func(b []byte) { b[9] = 99 },
	} {
		dir := t.TempDir()
		writeLog(t, dir, Options{}, "A", "B")
		seg := readFile(t, segPath(dir, 1))
		tail := encode(t, 3, [32]byte{}, "C")
		edit(tail)
		refreshCRC(tail)
		seg = append(seg, tail...)
		writeFile(t, segPath(dir, 1), seg)

		if _, _, err := Open(dir, Options{}, nil); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: got %v, want ErrCorrupt", name, err)
		}
		if got := fileSize(t, segPath(dir, 1)); got != int64(len(seg)) {
			t.Errorf("%s: segment is %d bytes after Open, want %d (untouched)", name, got, len(seg))
		}
	}
}

// TestWrittenAfterOpenAt: opening from a saved position reads no record
// before it, yet the next record still gets a time no lower than the last
// one covered.
func TestWrittenAfterOpenAt(t *testing.T) {
	setClock(t, 9_000)
	dir := t.TempDir()
	writeLog(t, dir, Options{}, "A", "B")
	l, _, _ := mustOpen(t, dir, Options{})
	p, err := l.Position()
	if err != nil {
		t.Fatal(err)
	}
	l.Close()

	setClock(t, 1_000)
	l, _, err = OpenAt(dir, Options{}, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := mustAppend(t, l, "C")
	r, err := l.Read(id)
	l.Close()
	if err != nil || r.Written != 9_000 {
		t.Fatalf("record %d written %d (%v), want 9000", id, r.Written, err)
	}
}

// TestClockAhead: a record written while the clock was two hours ahead is
// reported when the clock is right again; within a minute it is not.
func TestClockAhead(t *testing.T) {
	const hour = int64(time.Hour / time.Millisecond)
	setClock(t, 10*hour+2*hour) // writing, two hours ahead
	dir := t.TempDir()
	writeLog(t, dir, Options{}, "A")

	setOpenClock := func(ms int64) {
		openNow = func() time.Time { return time.UnixMilli(ms) }
		t.Cleanup(func() { openNow = time.Now })
	}
	setOpenClock(10 * hour) // the real time
	l, rep, _ := mustOpen(t, dir, Options{})
	l.Close()
	if rep.ClockAhead != 2*time.Hour || !rep.Notable() {
		t.Errorf("ClockAhead = %v (notable %v), want 2h", rep.ClockAhead, rep.Notable())
	}

	setOpenClock(12*hour - 30_000) // 30 s behind: normal drift
	l, rep, _ = mustOpen(t, dir, Options{})
	l.Close()
	if rep.ClockAhead != 0 || rep.Notable() {
		t.Errorf("30 s: ClockAhead = %v, want 0", rep.ClockAhead)
	}
}
