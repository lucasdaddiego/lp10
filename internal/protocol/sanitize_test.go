package protocol

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// Every class a device string could use to break out of its cell is
// stripped: C0 and DEL (ESC starts a CSI/OSC, BEL ends an OSC), C1 (U+009B is
// a one-rune CSI on some terminals), the bidi embeddings, overrides and
// isolates (a reversed title), the invisible format runes, the private-use
// and the unassigned code points. The separators are not among them: see
// TestPrintableTurnsSeparatorsIntoOneSpace.
func TestPrintableStripsEveryControlClass(t *testing.T) {
	var hostile []rune
	for r := range rune(0x20) {
		if r != '\t' && r != '\n' && r != '\r' {
			hostile = append(hostile, r) // C0
		}
	}
	hostile = append(hostile, 0x7f) // DEL
	for r := rune(0x80); r < 0xa0; r++ {
		hostile = append(hostile, r) // C1
	}
	hostile = append(hostile,
		'\u061c', '\u200e', '\u200f', // ALM, LRM, RLM
		'\u202a', '\u202b', '\u202c', '\u202d', '\u202e', // LRE RLE PDF LRO RLO
		'\u2066', '\u2067', '\u2068', '\u2069', // LRI RLI FSI PDI
		'\u200b', '\u00ad', '\ufeff', '\u2060', // ZWSP, soft hyphen, BOM, word joiner
		'\ue000', '\U000f0000', // private use (Co)
		// unassigned (Cn): two noncharacters, which stay so for ever, and the
		// reserved slot between the bidi isolates and the deprecated formats
		'\uffff', '\ufdd0', '\u2065',
	)
	for _, r := range hostile {
		in := "x" + string(r) + "y"
		if got := Printable(in); got != "xy" {
			t.Errorf("Printable(%+q) = %+q, want \"xy\"", in, got)
		}
	}
	// all of them at once, around real text
	in := "Big" + string(hostile) + " Bang"
	if got := Printable(in); got != "Big Bang" {
		t.Errorf("Printable(all classes) = %+q, want \"Big Bang\"", got)
	}
}

// A separator is a word boundary, so it becomes a space instead of going: the
// non-ASCII spaces (Zs), the line and paragraph separators, the tab, CR and
// LF. A run of them is one space, and the ASCII spaces after it fold in.
// Dropped, "Daft\u00a0Punk" read "DaftPunk".
func TestPrintableTurnsSeparatorsIntoOneSpace(t *testing.T) {
	for _, r := range []rune{'\u00a0', '\u3000', '\u2000', '\u202f', '\u2028', '\u2029', '\t', '\n', '\r'} {
		in := "x" + string(r) + "y"
		if got := Printable(in); got != "x y" {
			t.Errorf("Printable(%+q) = %+q, want \"x y\"", in, got)
		}
	}
	for in, want := range map[string]string{
		"Daft\u00a0Punk":                    "Daft Punk",
		"椎名林檎\u3000宇多田":                     "椎名林檎 宇多田",
		"Line1\nLine2":                      "Line1 Line2",
		"Line1\r\n  Line2":                  "Line1 Line2", // a run, and the indent after it
		"a\t\u00a0\u2028\nb":                "a b",
		"a \tb":                             "a b",  // after an ASCII space: no second one
		"a\t\x1b b":                         "a b",  // a stripped control inside the run
		"a  b":                              "a  b", // ASCII spaces alone stay as they are
		"e\n\u0301":                         "e \u0301",
		"a\u200d\nb":                        "a b", // the ZWJ joined a and the break: gone
		"a\n\u200db":                        "a b",
		"A\u0301\u0301\u0301\u0301\t\u0301": "\u00c1\u0301\u0301\u0301 \u0301", // the space ends the mark run
	} {
		if got := Printable(in); got != want {
			t.Errorf("Printable(%+q) = %+q, want %+q", in, got, want)
		}
	}
}

// Printable does not trim: a space at either edge stays, the caller's own (the
// search box passes each typed character through it) and a separator's.
// Only Bounded trims.
func TestPrintableKeepsEdgeSpaces(t *testing.T) {
	for in, want := range map[string]string{
		" ":         " ",
		"\t":        " ",
		"\u00a0":    " ",
		" x ":       " x ",
		"\nx\r\n":   " x ",
		"x\u2028":   "x ",
		"\u3000 x":  " x",
		"x \u00a0 ": "x ",
	} {
		if got := Printable(in); got != want {
			t.Errorf("Printable(%+q) = %+q, want %+q", in, got, want)
		}
	}
	if got := Bounded("\tx\u00a0\n", 8); got != "x" {
		t.Errorf("Bounded = %+q, want the edges trimmed", got)
	}
}

// Real metadata passes untouched: accents, other scripts, emoji, the ASCII
// space, and punctuation the wire format itself uses.
func TestPrintableKeepsRealText(t *testing.T) {
	for _, s := range []string{
		"Usted Señalemelo",
		"Big Bang",
		"Live: At Wembley (2024)",
		"ナルト",
		"مرحبا",
		"Ελληνικά",
		"🎵 \U0001f1e6\U0001f1f7",
		"a;b,c@d",
		"",
		"   ",
	} {
		if got := Printable(s); got != s {
			t.Errorf("Printable(%q) = %q, want unchanged", s, got)
		}
	}
}

func TestPrintableCapsCombiningMarkFloods(t *testing.T) {
	// A zalgo run is ONE grapheme cluster — ansi.Truncate can never clip it —
	// so the flood must be bounded here at the parse boundary. NFC folds the
	// first mark into the base (A+0301 = Á); the cap keeps maxMarkRun more.
	flood := "A" + strings.Repeat("\u0301", 10000)
	want := "\u00c1" + strings.Repeat("\u0301", maxMarkRun)
	if got := Printable(flood); got != want {
		t.Errorf("Printable(flood) kept %d runes, want composed base + %d marks",
			len([]rune(got)), maxMarkRun)
	}
	// Legit stacks under the cap survive whole: Thai vowel + tone mark
	// (U+0E49 is category Mn), and a keycap sequence (VS16 U+FE0F Mn +
	// combining enclosing keycap U+20E3 Me).
	for _, s := range []string{"\u0e19\u0e49\u0e33", "1\ufe0f\u20e3"} {
		if got := Printable(s); got != s {
			t.Errorf("Printable(%q) = %q, want unchanged", s, got)
		}
	}
	// A non-mark resets the run: marks in separate words don't pool into one cap.
	sep := "\u00e1\u0301 \u00e1\u0301"
	if got := Printable(sep); got != sep {
		t.Errorf("Printable(%q) = %q, want unchanged", sep, got)
	}
	// A stripped control does not reset it: hiding a BEL between two halves
	// of a flood must not double the cap.
	split := "A" + strings.Repeat("\u0301", 10) + "\x07" + strings.Repeat("\u0301", 10)
	if got := Printable(split); got != want {
		t.Errorf("Printable(flood split by BEL) = %+q, want %+q", got, want)
	}
}

// clusterRunes is the rune count of the longest grapheme cluster of s, by the
// segmentation the frame measures with.
func clusterRunes(s string) int {
	longest := 0
	for s != "" {
		seg, _ := ansi.FirstGraphemeCluster(s, ansi.GraphemeWidth)
		if seg == "" {
			break
		}
		longest = max(longest, utf8.RuneCountInString(seg))
		s = s[len(seg):]
	}
	return longest
}

// The mark cap bounds one kind of unclippable cluster. A run of Hangul
// leading consonants (Lo), of skin-tone modifiers (Sk), of emoji chained by
// ZWJ or of virama-joined consonants is one grapheme cluster as well: the
// frame measures 200 of them as one or two cells while a terminal that counts
// per code point paints hundreds. Every cluster is cut to maxClusterRunes.
func TestPrintableCapsEveryClusterFlood(t *testing.T) {
	title := "Big " + strings.Repeat("\u1100", 300) + " Bang"
	chain := strings.Repeat("\U0001f468\u200d", 300) + "\U0001f468"
	for _, c := range []struct {
		name, in string
		single   bool // one cluster: one cap's worth is all that may be left
	}{
		{"Hangul leading consonants", strings.Repeat("\u1100", 300), true},
		{"skin tones on a letter", "a" + strings.Repeat("\U0001f3fb", 300), true},
		{"skin tones on an emoji", "\U0001f44d" + strings.Repeat("\U0001f3fb", 300), true},
		{"conjunct chain", strings.Repeat("\u0915\u094d", 300) + "\u0915", true},
		{"emoji chained by ZWJ", chain, false},
		// each cluster cut on its own would join the next: V×10 V×10 …
		{"jamo the cut would rejoin", strings.Repeat(strings.Repeat("\u1161", 12)+"\u11a8", 20), true},
		{"flood inside a title", title, false},
	} {
		got := Printable(c.in)
		if n := clusterRunes(got); n > maxClusterRunes {
			t.Errorf("%s: a cluster of %d runes survived, cap %d", c.name, n, maxClusterRunes)
		}
		if n := utf8.RuneCountInString(got); c.single && n > maxClusterRunes {
			t.Errorf("%s: kept %d runes of a single-cluster flood, want at most %d", c.name, n, maxClusterRunes)
		}
		if again := Printable(got); again != got {
			t.Errorf("%s: a second pass changed the result: %+q -> %+q", c.name, got, again)
		}
	}
	if got, want := Printable(title), "Big "+strings.Repeat("\u1100", maxClusterRunes)+" Bang"; got != want {
		t.Errorf("the text around a flood: %+q, want %+q", got, want)
	}
	// a cut that lands on a ZWJ drops the ZWJ alone: the chain goes on as
	// clusters of five emoji, none of them lost, no joiner left dangling
	got := Printable(chain)
	if n := strings.Count(got, "\U0001f468"); n != 301 || strings.HasSuffix(got, "\u200d") || strings.Contains(got, "\u200d\u200d") {
		t.Errorf("the cut chain keeps %d of 301 emoji, tail %+q", n, got[max(0, len(got)-14):])
	}
	// Real clusters under the cap survive whole: the longest emoji sequence
	// Unicode recommends (a kiss with two skin tones, ten runes), a family,
	// a five-consonant Devanagari conjunct, an old-Hangul syllable (its
	// leading consonant has no precomposed form, so NFC leaves the jamo).
	for _, s := range []string{
		"\U0001f469\U0001f3fb\u200d\u2764\ufe0f\u200d\U0001f48b\u200d\U0001f468\U0001f3fc",
		"\U0001f468\u200d\U0001f469\u200d\U0001f467\u200d\U0001f466",
		"\u0930\u094d\u0924\u094d\u0938\u094d\u0928\u094d\u092f",
		"\u113c\u113c\u1161\u11a8",
		strings.Repeat("\U0001f44d\U0001f3fd", 20), // many short clusters are not one long one
	} {
		if got := Printable(s); got != s {
			t.Errorf("Printable(%+q) = %+q, want unchanged", s, got)
		}
	}
}

func TestPrintableKeepsZWJInsideEmojiSequences(t *testing.T) {
	family := "\U0001f468\u200d\U0001f469\u200d\U0001f466" // family: man+ZWJ+woman+ZWJ+boy
	if got := Printable(family); got != family {
		t.Errorf("Printable(family emoji) = %q, want unchanged", got)
	}
	// Outside a joined pair the ZWJ stays stripped (leading, trailing, and
	// runs collapse): it is still an invisible Cf character everywhere else.
	if got := Printable("\u200da\u200d"); got != "a" {
		t.Errorf("Printable = %q, want %q (bare ZWJs stripped)", got, "a")
	}
	if got := Printable("a\u200d\u200d\u200db"); got != "a\u200db" {
		t.Errorf("Printable = %q, want single ZWJ kept (run collapses)", got)
	}
	// A stripped control between the ZWJ and the next rune unarms the join:
	// in "a ZWJ ESC b" the ZWJ joined a and the ESC, and keeping it would
	// fabricate an a-b join that was never in the input.
	if got := Printable("a\u200d\x1bb"); got != "ab" {
		t.Errorf("Printable = %q, want %q (stripped rune unarms the join)", got, "ab")
	}
}

// Invalid UTF-8 cannot smuggle a raw byte through: each bad byte becomes
// U+FFFD, which is printable, and the result is valid UTF-8.
func TestPrintableReplacesInvalidUTF8(t *testing.T) {
	if got := Printable("a\xffb\xc3"); got != "a\ufffdb\ufffd" {
		t.Errorf("Printable(invalid) = %+q", got)
	}
	// a C1 control written as its raw single byte is invalid UTF-8, not C1
	if got := Printable("a\x9b31mb"); got != "a\ufffd31mb" {
		t.Errorf("Printable(raw 0x9b) = %+q", got)
	}
}

// Bounded strips, cuts to n runes (not bytes), trims, and strips once more:
// a zero-width joiner the cut leaves at the edge goes.
func TestBounded(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
	}{
		{"  Rock\x1b[31m  ", 16, "Rock[31m"},
		{"Señalemelo", 4, "Seña"},
		{"ab \u200dcd", 3, "ab"},
		{"x", -1, ""},
	}
	for _, c := range cases {
		if got := Bounded(c.in, c.n); got != c.want {
			t.Errorf("Bounded(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}
