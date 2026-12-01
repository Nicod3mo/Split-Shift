package safetext

import (
	"math/rand/v2"
	"strings"
	"testing"
)

// Invisible or special runes, spelled as code points so the test source
// stays free of literal control and bidi characters.
const (
	rc  = string(rune(0xFFFD)) // replacement character
	rlo = string(rune(0x202E)) // right-to-left override
	lri = string(rune(0x2066)) // left-to-right isolate
	csi = string(rune(0x9B))   // 8-bit CSI
	osc = string(rune(0x9D))   // 8-bit OSC
	st  = string(rune(0x9C))   // 8-bit string terminator
	nel = string(rune(0x85))   // next line
)

func TestClean(t *testing.T) {
	cases := map[string]string{
		"plain":                      "plain",
		"WO-48213 · filter swap":     "WO-48213 · filter swap",
		"tab\there\nnew\rline":       "tab here new line",
		"\x1b]0;pwned\x07title":      rc + "]0;pwned" + rc + "title",
		"\x1b[2J\x1b[Hclear":         rc + "[2J" + rc + "[Hclear",
		"bidi" + rlo + "override":    "bidi" + rc + "override",
		"c1" + csi + "csi":           "c1" + rc + "csi",
		"del\x7f":                    "del" + rc,
		"bad\xffutf8":                "bad" + rc + "utf8",
		"wide 日本語 ok":                "wide 日本語 ok",
		"":                           "",
		"replacement " + rc + " ok":  "replacement " + rc + " ok",
		"zero width" + lri + "joins": "zero width" + rc + "joins",
	}
	for in, want := range cases {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
		if err := VerifyFrame(Clean(in)); err != nil {
			t.Errorf("Clean(%q) not safe: %v", in, err)
		}
	}
}

func TestSanitizeFrameKeepsSGR(t *testing.T) {
	in := "\x1b[1;38;2;47;129;247mA lane\x1b[m \x1b[38:2::1:2:3mx\x1b[0m\nnext line ●─▲ " + rc
	if got := SanitizeFrame(in); got != in {
		t.Fatalf("SGR frame changed:\n got %q\nwant %q", got, in)
	}
}

func TestSanitizeFrameStripsEverythingElse(t *testing.T) {
	cases := map[string]string{
		"title\x1b]0;evil\x07ok":                           "titleok",
		"title\x1b]2;evil\x1b\\ok":                         "titleok",
		"link\x1b]8;;http://x\x07a":                        "linka",
		"\x1b[2J\x1b[Hhome":                                "home",
		"\x1b[?1049hscreen":                                "screen",
		"\x1b[?25lcursor":                                  "cursor",
		"\x1b[>4;1mmodkeys":                                "modkeys",
		"\x1b[?1mprivate sgr":                              "private sgr",
		"\x1b[1 qcursor style":                             "cursor style",
		"\x1bcreset":                                       "reset",
		"\x1b7save\x1b8":                                   "save",
		"\x1b(Bcharset":                                    "charset",
		"\x1bPdcs payload\x1b\\after":                      "after",
		"\x1b_apc\x1b\\after":                              "after",
		"\x1b^pm\x1b\\after":                               "after",
		"\x1bXsos\x1b\\after":                              "after",
		"c1 " + csi + "2Jcsi":                              "c1 csi",
		"c1 " + osc + "0;t" + st + "osc":                   "c1 osc",
		"c1 " + nel + "nel":                                "c1 nel",
		"cr\r\nlf":                                         "cr\nlf",
		"tab\tbell\x07bs\x08del\x7f":                       "tabbellbsdel",
		"bidi" + rlo + lri + "x":                           "bidix",
		"bad\xff\xfeutf8":                                  "badutf8",
		"unterminated \x1b]0;never ends":                   "unterminated ",
		"trailing esc \x1b":                                "trailing esc ",
		"long sgr \x1b[" + strings.Repeat("1;", 40) + "mx": "long sgr x",
	}
	for in, want := range cases {
		got := SanitizeFrame(in)
		if got != want {
			t.Errorf("SanitizeFrame(%q) = %q, want %q", in, got, want)
		}
		if err := VerifyFrame(got); err != nil {
			t.Errorf("SanitizeFrame(%q) not safe: %v", in, err)
		}
	}
}

// TestSanitizeFrameRandom checks the invariant on random byte soup biased
// towards escape and control bytes.
func TestSanitizeFrameRandom(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	alphabet := []byte("\x1b[]P_^X\\;:0123456789m?>Hh\x07\x9b\x9c\xc2\x8d\r\n\t aZ\xe2\x80\xae\xff")
	for range 20000 {
		n := rng.IntN(40)
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[rng.IntN(len(alphabet))]
		}
		got := SanitizeFrame(string(b))
		if err := VerifyFrame(got); err != nil {
			t.Fatalf("SanitizeFrame(%q) = %q: %v", b, got, err)
		}
		if again := SanitizeFrame(got); again != got {
			t.Fatalf("not idempotent: %q -> %q -> %q", b, got, again)
		}
	}
}

func TestVerifyFrameRejects(t *testing.T) {
	for _, s := range []string{"\x1b]0;x\x07", "\x1b[2J", "a\rb", "\x07", csi, "\x1bc", "\xff", "\x1b[1;2", rlo} {
		if VerifyFrame(s) == nil {
			t.Errorf("VerifyFrame(%q) accepted unsafe text", s)
		}
	}
}
