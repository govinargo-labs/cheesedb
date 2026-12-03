package ledger

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"
)

// filterStory: last week's emails and a chat, then today's.
type filterStory struct {
	email1, chat, mEmail, mChat, mBoth, email2, mNew ID
	at                                               int64 // unix ms between the two
}

func writeFilterStory(t *testing.T, l *Ledger) filterStory {
	t.Helper()
	var s filterStory
	s.email1 = must(l.AddLot("email", []byte("invoice 4411 is wrong")))
	s.chat = must(l.AddLot("chat", []byte("customer is angry")))
	s.mEmail = must(l.Remember([]byte("4411 needs a fix"), Leg{s.email1}))
	s.mChat = must(l.Remember([]byte("customer mood: angry"), Leg{s.chat}))
	s.mBoth = must(l.Remember([]byte("angry about 4411"), Leg{s.mEmail, s.mChat}))
	time.Sleep(5 * time.Millisecond)
	s.at = time.Now().UnixMilli()
	time.Sleep(5 * time.Millisecond)
	s.email2 = must(l.AddLot("email", []byte("4411 fixed")))
	s.mNew = must(l.Remember([]byte("4411 is fixed"), Leg{s.email2}, Leg{s.mEmail}))
	return s
}

// TestActiveWhere: each filter alone, combined, and with a place.
func TestActiveWhere(t *testing.T) {
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	s := writeFilterStory(t, l)
	since := s.at
	for _, tc := range []struct {
		name string
		f    Filter
		want []ID
	}{
		{"none", Filter{}, []ID{s.mEmail, s.mChat, s.mBoth, s.mNew}},
		{"since", Filter{Since: since}, []ID{s.mNew}},
		{"until", Filter{Until: since}, []ID{s.mEmail, s.mChat, s.mBoth}},
		{"from email1", Filter{From: s.email1}, []ID{s.mEmail, s.mBoth, s.mNew}},
		{"from a memory", Filter{From: s.mChat}, []ID{s.mChat, s.mBoth}},
		{"source chat", Filter{SourceType: "chat"}, []ID{s.mChat, s.mBoth}},
		{"source email", Filter{SourceType: "email"}, []ID{s.mEmail, s.mBoth, s.mNew}},
		{"source unknown", Filter{SourceType: "fax"}, nil},
		{"email since", Filter{SourceType: "email", Since: since}, []ID{s.mNew}},
		{"from chat until", Filter{From: s.chat, Until: since}, []ID{s.mChat, s.mBoth}},
		{"future", Filter{Since: time.Now().Add(time.Hour).UnixMilli()}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := must(l.ActiveWhere(tc.f)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ActiveWhere(%+v) = %v, want %v", tc.f, got, tc.want)
			}
		})
	}

	// The type cache catches up with lots added after it was built.
	fax := must(l.AddLot("fax", []byte("a fax")))
	m := must(l.Remember([]byte("faxed"), Leg{fax}))
	if got := must(l.ActiveWhere(Filter{SourceType: "fax"})); !reflect.DeepEqual(got, []ID{m}) {
		t.Errorf("after a new fax lot: %v, want [%d]", got, m)
	}
	if _, err := l.ActiveWhere(Filter{From: 999}); !errors.Is(err, ErrUnknownID) {
		t.Errorf("From an unknown id: %v, want ErrUnknownID", err)
	}
	if _, err := l.ActiveWhere(Filter{Since: -1}); !errors.Is(err, ErrBadArgument) {
		t.Errorf("Since before 1970: %v, want ErrBadArgument", err)
	}
}

// TestSearchWhere: a filtered search returns the exact top k among the
// items that match, lots included.
func TestSearchWhere(t *testing.T) {
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	s := writeFilterStory(t, l)
	must(0, l.CreateIndex("default", testDims, "test-model"))
	all := []ID{s.email1, s.chat, s.mEmail, s.mChat, s.mBoth, s.email2, s.mNew}
	for _, id := range all {
		must(0, l.Embed("default", id, vecFor(id)))
	}
	ids := func(hits []Hit) []ID {
		var out []ID
		for _, h := range hits {
			out = append(out, h.ID)
		}
		slices.Sort(out)
		return out
	}
	got := ids(must(l.SearchWhere("default", vecFor(s.chat), len(all), Filter{SourceType: "chat"})))
	if want := []ID{s.chat, s.mChat, s.mBoth}; !reflect.DeepEqual(got, want) {
		t.Errorf("chat search = %v, want %v", got, want)
	}
	got = ids(must(l.SearchWhere("default", vecFor(s.email2), 2, Filter{Since: s.at})))
	if want := []ID{s.email2, s.mNew}; !reflect.DeepEqual(got, want) {
		t.Errorf("since search = %v, want %v", got, want)
	}
	// The best match overall is filtered out; the top 1 among the rest is
	// still found.
	hits := must(l.SearchWhere("default", vecFor(s.email1), 1, Filter{From: s.mEmail}))
	if len(hits) != 1 || !slices.Contains([]ID{s.mEmail, s.mBoth, s.mNew}, hits[0].ID) {
		t.Errorf("from search = %v", hits)
	}
}
