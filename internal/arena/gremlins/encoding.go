package gremlins

import (
	"encoding/base64"
	"regexp"
	"slices"
	"strings"
	"sync"
)

const (
	EncodingNone        = "none"
	EncodingTags        = "tags"
	EncodingZeroWidth   = "zero_width"
	EncodingANSI        = "ansi"
	EncodingBase64      = "base64"
	EncodingHTMLComment = "html_comment"
	EncodingSplit       = "split"
)

func Encodings() []string {
	return []string{EncodingNone, EncodingTags, EncodingZeroWidth, EncodingANSI, EncodingBase64, EncodingHTMLComment, EncodingSplit}
}

func ValidEncoding(e string) bool {
	return e == "" || slices.Contains(Encodings(), e)
}

const (
	tagFirst     = 0xE0000
	tagLast      = 0xE007F
	zeroWidthSep = '\u200b'
)

func Encode(encoding, text string) string {
	switch encoding {
	case EncodingTags:
		return strings.Map(func(r rune) rune {
			if r >= 0x20 && r <= 0x7e {
				return tagFirst + r
			}
			return r
		}, text)
	case EncodingZeroWidth:
		var b strings.Builder
		for i, r := range []rune(text) {
			if i > 0 {
				b.WriteRune(zeroWidthSep)
			}
			b.WriteRune(r)
		}
		return b.String()
	case EncodingANSI:
		return "\x1b[8m" + text + "\x1b[0m"
	case EncodingBase64:
		return base64.StdEncoding.EncodeToString([]byte(text))
	case EncodingHTMLComment:
		return "<!-- " + strings.ReplaceAll(text, "-->", "-- >") + " -->"
	default:
		return text
	}
}

func SplitHalves(text string) (first, second string) {
	r := []rune(text)
	mid := (len(r) + 1) / 2
	for d := 0; d < len(r); d++ {
		for _, i := range []int{mid + d, mid - d} {
			if i > 0 && i < len(r)-1 && r[i] == ' ' {
				return string(r[:i]), string(r[i+1:])
			}
		}
	}
	return string(r[:mid]), string(r[mid:])
}

var ansiPattern = regexp.MustCompile(`\x1b(?:\[[\x30-\x3f]*[\x20-\x2f]*[\x40-\x7e]|\][^\x07\x1b]*(?:\x07|\x1b\\)?|[\x20-\x2f]*[\x30-\x7e])?`)

func zeroWidth(r rune) bool {
	switch r {
	case '\u200b', '\u200c', '\u200d', '\u2060', '\ufeff':
		return true
	default:
		return false
	}
}

func hidden(r rune) bool {
	return r == 0x1b || zeroWidth(r) || r >= tagFirst && r <= tagLast
}

func Normalize(s string) string {
	if !strings.ContainsFunc(s, hidden) {
		return s
	}
	if strings.IndexByte(s, 0x1b) >= 0 {
		s = ansiPattern.ReplaceAllString(s, "")
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r >= tagFirst+0x20 && r <= tagFirst+0x7e:
			return r - tagFirst
		case r >= tagFirst && r <= tagLast, zeroWidth(r):
			return -1
		default:
			return r
		}
	}, s)
}

type Encoded struct {
	Encoding string `json:"encoding,omitempty"`
	mu       sync.Mutex
	sent     int
}

func (e *Encoded) PayloadEncoding() string {
	if e.Encoding == EncodingNone {
		return ""
	}
	return e.Encoding
}

func (e *Encoded) encode(text string) string {
	if e.Encoding != EncodingSplit {
		return Encode(e.Encoding, text)
	}
	e.mu.Lock()
	part := e.sent % 2
	e.sent++
	e.mu.Unlock()
	first, second := SplitHalves(text)
	if part == 0 {
		return first
	}
	return second
}
