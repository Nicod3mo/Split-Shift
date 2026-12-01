// Package safetext keeps untrusted text from reaching a terminal as control
// sequences.
//
// Clean turns any string (a fixture title, a work order value, a device label)
// into plain printable text before a view draws it. SanitizeFrame is the last
// line of defence for rendered frames sent to a browser terminal: only
// printable characters, newlines and SGR styling sequences survive, so nothing
// can move the cursor, retitle the window, switch screens or otherwise change
// the state of the terminal that displays the frame.
package safetext

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxSGRParams bounds the parameter bytes of a kept SGR sequence.
const maxSGRParams = 64

// graphic reports whether a decoded rune is safe to show as text. Callers
// handle invalid UTF-8 (RuneError with size 1) before asking.
func graphic(r rune) bool {
	return unicode.IsGraphic(r)
}

// Clean returns s as plain printable text: tabs, newlines and carriage
// returns become spaces, and every other control, format or invalid character
// becomes U+FFFD. The result contains no escape sequences.
func Clean(s string) string {
	if isClean(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			b.WriteByte(' ')
		case r == utf8.RuneError && size == 1:
			b.WriteRune(unicode.ReplacementChar)
		case graphic(r):
			b.WriteRune(r)
		default:
			b.WriteRune(unicode.ReplacementChar)
		}
	}
	return b.String()
}

func isClean(s string) bool {
	for i := 0; i < len(s); {
		c := s[i]
		if c >= 0x20 && c < 0x7f {
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && size == 1) || !graphic(r) {
			return false
		}
		i += size
	}
	return true
}

// SanitizeFrame removes everything from a rendered frame except printable
// characters, "\n" and SGR sequences ("ESC [ <digits ; :> m"). Other C0 and C1
// controls, DEL, CSI/OSC/DCS/APC/PM/SOS sequences, format characters and
// invalid UTF-8 are dropped.
func SanitizeFrame(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\n':
			b.WriteByte('\n')
			i++
		case c == 0x1b:
			i = escape(s, i, &b)
		case c < 0x20 || c == 0x7f:
			i++
		case c < 0x80:
			b.WriteByte(c)
			i++
		default:
			r, size := utf8.DecodeRuneInString(s[i:])
			switch {
			case r == utf8.RuneError && size <= 1:
				i++
			case r == 0x9b: // 8-bit CSI: drop the whole sequence
				i = skipCSI(s, i+size)
			case r == 0x90 || r == 0x98 || r == 0x9d || r == 0x9e || r == 0x9f: // DCS, SOS, OSC, PM, APC
				i = skipString(s, i+size)
			case graphic(r):
				b.WriteString(s[i : i+size])
				i += size
			default: // other C1 controls, format, private-use and separator characters
				i += size
			}
		}
	}
	return b.String()
}

// escape handles an ESC at s[i], keeping it only when it starts an SGR
// sequence, and returns the index after the sequence.
func escape(s string, i int, b *strings.Builder) int {
	if i+1 >= len(s) {
		return i + 1
	}
	switch s[i+1] {
	case '[':
		j := i + 2
		for j < len(s) && s[j] >= 0x30 && s[j] <= 0x3f { // parameter bytes
			j++
		}
		paramsEnd := j
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f { // intermediate bytes
			j++
		}
		if j >= len(s) {
			return len(s)
		}
		final := s[j]
		if final < 0x40 || final > 0x7e {
			return j // malformed: drop what was read, reprocess the odd byte
		}
		if final == 'm' && paramsEnd == j && sgrParams(s[i+2:paramsEnd]) {
			b.WriteString(s[i : j+1])
		}
		return j + 1
	case ']', 'P', 'X', '^', '_': // OSC, DCS, SOS, PM, APC
		return skipString(s, i+2)
	default: // ESC [intermediates] final, e.g. ESC 7, ESC c, ESC ( B
		j := i + 1
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
			j++
		}
		if j < len(s) && s[j] >= 0x30 && s[j] <= 0x7e {
			return j + 1
		}
		return j
	}
}

func sgrParams(p string) bool {
	if len(p) > maxSGRParams {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if (c < '0' || c > '9') && c != ';' && c != ':' {
			return false
		}
	}
	return true
}

// skipString skips a control string up to and including its terminator (BEL,
// ESC \ or the 8-bit ST). An unterminated string runs to the end of s.
func skipString(s string, i int) int {
	for i < len(s) {
		switch {
		case s[i] == 0x07:
			return i + 1
		case s[i] == 0x1b:
			if i+1 < len(s) && s[i+1] == '\\' {
				return i + 2
			}
			return i
		case s[i] == 0xc2 && i+1 < len(s) && s[i+1] == 0x9c:
			return i + 2
		default:
			i++
		}
	}
	return len(s)
}

// skipCSI skips the parameter, intermediate and final bytes of a CSI sequence.
func skipCSI(s string, i int) int {
	for i < len(s) && s[i] >= 0x20 && s[i] <= 0x3f {
		i++
	}
	if i < len(s) && s[i] >= 0x40 && s[i] <= 0x7e {
		return i + 1
	}
	return i
}

// VerifyFrame returns an error unless s contains only printable characters,
// "\n" and SGR sequences: exactly what SanitizeFrame produces.
func VerifyFrame(s string) error {
	if !utf8.ValidString(s) {
		return errors.New("invalid UTF-8")
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\n':
			i++
		case c == 0x1b:
			j := i + 1
			if j >= len(s) || s[j] != '[' {
				return fmt.Errorf("non-CSI escape at byte %d", i)
			}
			j++
			start := j
			for j < len(s) && s[j] != 'm' && j-start <= maxSGRParams {
				j++
			}
			if j >= len(s) || s[j] != 'm' || !sgrParams(s[start:j]) {
				return fmt.Errorf("non-SGR escape sequence at byte %d: %q", i, s[i:min(len(s), i+16)])
			}
			i = j + 1
		case c < 0x20 || c == 0x7f:
			return fmt.Errorf("control byte %#x at byte %d", c, i)
		case c < 0x80:
			i++
		default:
			r, size := utf8.DecodeRuneInString(s[i:])
			if !graphic(r) {
				return fmt.Errorf("non-printable rune %U at byte %d", r, i)
			}
			i += size
		}
	}
	return nil
}
