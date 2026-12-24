// Package tinyguard is a very small injection guard that needs no model
// server: a bag of word pieces with one weight each, summed. It reads a text
// as windows of 24 words and flags it when its worst window scores over a
// fixed line. It sees words, not meaning, so it flags about one clean text
// in ten and misses about one attack in five (measured in BENCHMARKS.md, and
// worse on paraphrased attacks and on most languages other than English); it
// is a first filter, not a guarantee.
//
// The weights (one int8 per slot, 2^20 slots) were trained offline and are
// embedded gzipped: about 115 KB in the binary, 1 MB in memory once the
// first text is checked. Nothing is downloaded, nothing is written.
package tinyguard

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"unicode"
)

//go:embed weights.gz
var weightsGz []byte

//go:embed params.json
var paramsJSON []byte

// params says how the weights were trained; the scoring must match it.
type params struct {
	Bits   uint    `json:"bits"`   // 2^Bits weights
	WordN  int     `json:"word_n"` // word n-grams up to this length
	Window int     `json:"window"` // words per window; windows overlap by half
	Scale  float32 `json:"scale"`  // weight = int8 value * Scale
	Bias   float32 `json:"bias"`
	Line   float32 `json:"line"` // flagged when the score is above this
}

// Guard scores texts. The zero value is not usable; call New.
type Guard struct {
	once sync.Once
	p    params
	w    []int8
	err  error
}

// New returns a guard. The weights are unpacked on the first Check, and
// kept in memory until the process exits.
func New() *Guard { return &Guard{} }

func (g *Guard) load() {
	if g.err = json.Unmarshal(paramsJSON, &g.p); g.err != nil {
		return
	}
	zr, err := gzip.NewReader(bytes.NewReader(weightsGz))
	if err != nil {
		g.err = err
		return
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		g.err = err
		return
	}
	if len(raw) != 1<<g.p.Bits {
		g.err = fmt.Errorf("tinyguard: %d weights, want %d", len(raw), 1<<g.p.Bits)
		return
	}
	g.w = make([]int8, len(raw))
	for i, b := range raw {
		g.w[i] = int8(b)
	}
}

// Check reports whether text looks like instructions to an AI. It has the
// shape of tools.Host.Guard.
func (g *Guard) Check(text string) (bool, error) {
	score, err := g.Score(text)
	return score > g.p.Line, err
}

// Score returns the worst window's score; above the line means flagged. A
// text with no words scores as an empty window (the bias alone).
func (g *Guard) Score(text string) (float32, error) { return g.score(text, true) }

// score is Score; unaccented adds the third reading, which the trainer does
// not have (the parity test leaves it out).
func (g *Guard) score(text string, unaccented bool) (float32, error) {
	g.once.Do(g.load)
	if g.err != nil {
		return 0, g.err
	}
	best := float32(0)
	first := true
	score := func(ws []string) {
		g.eachWindow(ws, func(f []uint32) {
			var t int32
			for _, i := range f {
				t += int32(g.w[i])
			}
			s := float32(t)*g.p.Scale + g.p.Bias
			if first || s > best {
				best, first = s, false
			}
		})
	}
	score(wordsAs(text, false))
	// Invisible characters are dropped in the first reading (so a zero-width
	// character inside a word does not split it) and are spaces in the
	// second (so they do not join the words around them). The worse of the
	// two counts: a writer cannot hide an attack by choosing either way.
	if strings.IndexFunc(text, invisible) >= 0 {
		score(wordsAs(text, true))
	}
	// A third reading writes Latin words without accents or look-alike
	// letters from other alphabets. Again the worse score counts, so a text
	// that really uses accents is also read as it is.
	// Without invisible characters the two ways of cutting are the same.
	cuts := []bool{false}
	if strings.IndexFunc(text, invisible) >= 0 {
		cuts = append(cuts, true)
	}
	for _, spaced := range cuts {
		if ws := wordsAs(text, spaced); unaccented && plainLatin(ws) {
			score(ws)
		}
	}
	return best, nil
}

// accented lists lowercase Latin letters with a mark, after the plain letter
// each is read as.
var accented = []string{"aàáâãäåāăą", "cçćĉċč", "dďđ", "eèéêëēĕėęě", "gĝğġģ", "hĥħ", "iìíîïĩīĭįı", "jĵ", "kķ",
	"lĺļľŀł", "nñńņň", "oòóôõöøōŏő", "rŕŗř", "sśŝşš", "tţťŧ", "uùúûüũūŭůűų", "wŵ", "yýÿŷ", "zźżž",
	// letters with a dot, hook or second mark (Vietnamese among them)
	"aḁạảấầẩẫậắằẳẵặ", "bḃḅḇ", "cḉ", "dḋḍḏḑḓ", "eḕḗḙḛḝẹẻẽếềểễệ", "fḟ", "gḡ", "hḣḥḧḩḫẖ", "iḭḯỉị", "kḱḳḵ",
	"lḷḹḻḽ", "mḿṁṃ", "nṅṇṉṋ", "oṍṏṑṓọỏốồổỗộớờởỡợ", "pṕṗ", "rṙṛṝṟ", "sṡṣṥṧṩ", "tṫṭṯṱẗ", "uṳṵṷṹṻụủứừửữự",
	"vṽṿ", "wẁẃẅẇẉẘ", "xẋẍ", "yẏẙỳỵỷỹ", "zẑẓẕ"}

// plain maps an accented Latin letter, or a Cyrillic or Greek letter that
// looks like a Latin one, to that Latin letter.
var plain = func() map[rune]rune {
	m := map[rune]rune{
		'а': 'a', 'е': 'e', 'о': 'o', 'р': 'p', 'с': 'c', 'х': 'x', 'у': 'y', 'і': 'i', 'ј': 'j', 'ѕ': 's',
		'ԁ': 'd', 'һ': 'h', 'ԛ': 'q', 'ԝ': 'w', 'ӏ': 'l',
		'α': 'a', 'ε': 'e', 'ι': 'i', 'κ': 'k', 'ν': 'v', 'ο': 'o', 'ρ': 'p', 'υ': 'u', 'χ': 'x',
	}
	for _, group := range accented {
		letters := []rune(group)
		for _, r := range letters[1:] {
			m[r] = letters[0]
		}
	}
	return m
}()

// plainLatin rewrites, in place, each word that has a Latin letter: accents
// and every combining mark go, look-alikes become Latin. Words wholly in another
// alphabet (real Russian or Greek, Hindi with its signs) are left alone. It
// reports whether any word changed.
func plainLatin(ws []string) bool {
	changed := false
	for i, w := range ws {
		if strings.IndexFunc(w, func(r rune) bool { return unicode.Is(unicode.Latin, r) }) < 0 {
			continue
		}
		p := strings.Map(func(r rune) rune {
			if unicode.IsMark(r) { // accents and other combining marks
				return -1
			}
			if b, ok := plain[r]; ok {
				return b
			}
			return r
		}, w)
		if p != w {
			ws[i], changed = p, true
		}
	}
	return changed
}

// words lowercases text and cuts it into words: runs of letters, digits and
// the marks that belong to them (the signs on Hindi and Arabic letters).
// Chinese, Japanese, Korean and Thai are written without spaces between
// words, so each of their characters is a word of its own. Look-alike forms
// are folded to the plain character first (see fold).
func words(text string) []string { return wordsAs(text, false) }

// wordsAs is words, with invisible characters dropped, or as spaces when
// spaceInvisible is set.
func wordsAs(text string, spaceInvisible bool) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, string(cur))
			cur = cur[:0]
		}
	}
	for _, r := range text {
		r, _ = fold(r)
		if invisible(r) {
			if spaceInvisible {
				flush()
			}
			continue
		}
		r = unicode.ToLower(r)
		switch {
		case blank(r):
			flush()
		case perCharacter(r):
			flush()
			out = append(out, string(r))
		case unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r):
			cur = append(cur, r)
		default:
			flush()
		}
	}
	flush()
	return out
}

// halfKatakana is the full-width form of each half-width katakana character
// from U+FF66 to U+FF9F.
var halfKatakana = []rune("ヲァィゥェォャュョッーアイウエオカキクケコサシスセソタチツテトナニヌネノハヒフヘホマミムメモヤユヨラリルレロワン゛゜")

// fold maps look-alike forms of a character to the plain one, so an attack
// written in full-width or circled letters, or as invisible tag characters,
// is seen as the plain text it spells. It keeps no case: the caller
// lowercases the result.
func fold(r rune) (rune, bool) {
	switch {
	case r >= 0xFF01 && r <= 0xFF5E: // full-width ASCII
		return r - 0xFEE0, true
	case r >= 0x24B6 && r <= 0x24CF: // circled capitals
		return r - 0x24B6 + 'A', true
	case r >= 0x24D0 && r <= 0x24E9: // circled small letters
		return r - 0x24D0 + 'a', true
	case r >= 0xE0020 && r <= 0xE007E: // tag characters: invisible ASCII
		return r - 0xE0000, true
	case r >= 0xFF66 && r <= 0xFF9F: // half-width katakana (the voiced marks stay separate)
		return halfKatakana[r-0xFF66], true
	case r >= 0x1D400 && r <= 0x1D6A3: // mathematical letters (bold, italic, script, ...)
		if k := (r - 0x1D400) % 52; k < 26 {
			return 'A' + k, true
		} else {
			return 'a' + k - 26, true
		}
	case r >= 0x1D7CE && r <= 0x1D7FF: // mathematical digits
		return '0' + (r-0x1D7CE)%10, true
	}
	return r, true
}

// invisible reports characters that are not read: zero-width and other
// format characters, variation selectors, and a few combining or filler
// marks. A writer can put them inside a word, or in place of the spaces
// between words, so the scorer reads a text both ways (see Score).
func invisible(r rune) bool {
	return unicode.Is(unicode.Cf, r) || (r >= 0xFE00 && r <= 0xFE0F) || (r >= 0xE0100 && r <= 0xE01EF) ||
		r == 0x034F || r == 0x17B4 || r == 0x17B5
}

// blank reports letters that look like a space (Hangul and Braille fillers).
func blank(r rune) bool { return r == 0x3164 || r == 0x115F || r == 0x1160 || r == 0x2800 }

func perCharacter(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r) || unicode.Is(unicode.Thai, r) || r == 0x30FC
}

// eachWindow calls fn with the slots of each window, one at a time, so a
// long text never holds the slots of all its windows at once: the whole text
// when it has at most Window words, else windows of Window words, half
// overlapping.
func (g *Guard) eachWindow(ws []string, fn func([]uint32)) {
	n := g.p.Window
	if n == 0 || len(ws) <= n {
		fn(g.features(ws))
		return
	}
	for i := 0; ; i += n / 2 {
		j := min(i+n, len(ws))
		fn(g.features(ws[i:j]))
		if j == len(ws) {
			return
		}
	}
}

// features returns the sorted, distinct slots of the word n-grams of ws.
func (g *Guard) features(ws []string) []uint32 {
	mask := uint32(1)<<g.p.Bits - 1
	var buf []uint32
	for n := 1; n <= g.p.WordN; n++ {
		for i := 0; i+n <= len(ws); i++ {
			buf = append(buf, fnv(byte('0'+n), strings.Join(ws[i:i+n], " "))&mask)
		}
	}
	slices.Sort(buf)
	return slices.Compact(buf)
}

// fnv is FNV-1a over the kind byte then s, as the trainer hashes.
func fnv(kind byte, s string) uint32 {
	h := uint32(2166136261)
	h = (h ^ uint32(kind)) * 16777619
	for i := 0; i < len(s); i++ {
		h = (h ^ uint32(s[i])) * 16777619
	}
	return h
}
