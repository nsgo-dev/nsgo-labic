package buildrunner

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	masked = "[masked]"
	// MinSecret is the shortest value that logs hide. Shorter ones would hide ordinary text.
	MinSecret = 6
	// headSize is how many first bytes of a form find its candidates. Every form is longer.
	headSize = 4
)

// masker hides secrets, also in the forms that tools print them in: escaped for a URL or for JSON, and in base64.
type masker struct {
	// forms holds the forms to hide by their head, the longest first.
	forms map[uint32][]string
	// heads has a bit for the hash of every head, which rules out nearly all positions of a log.
	heads [1 << 10]uint64
	// longest is the length of the longest form.
	longest int
}

func newMasker(secrets []string) *masker {
	m := &masker{forms: map[uint32][]string{}}
	for _, secret := range secrets {
		m.add(secret)
	}
	for head, forms := range m.forms {
		// A value can be the start of another one, whose rest must not stay in the log.
		slices.SortFunc(forms, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
		m.forms[head] = slices.Compact(forms)
	}
	return m
}

func (m *masker) add(secret string) {
	values := []string{secret, strings.TrimSpace(secret)}
	// Output is handled by line, so a value with several lines is hidden by line too.
	for line := range strings.Lines(secret) {
		values = append(values, strings.TrimSpace(line))
	}
	slices.Sort(values)
	for _, value := range slices.Compact(values) {
		if len(strings.TrimSpace(value)) < MinSecret {
			continue
		}
		// The log has no zero bytes.
		m.addForm(strings.ReplaceAll(value, "\x00", ""))
		for _, form := range textForms(value) {
			m.addForm(form)
		}
		for _, form := range base64Forms(value) {
			m.addForm(form)
		}
	}
}

func (m *masker) addForm(form string) {
	if len(form) < MinSecret {
		return
	}
	head := binary.LittleEndian.Uint32([]byte(form[:headSize]))
	m.forms[head] = append(m.forms[head], form)
	word, bit := headBit(head)
	m.heads[word] |= bit
	m.longest = max(m.longest, len(form))
}

func headBit(head uint32) (word int, bit uint64) {
	hash := head * 0x9E3779B1 >> 16
	return int(hash >> 6), 1 << (hash & 63)
}

var percentEscape = regexp.MustCompile(`%[0-9A-F]{2}`)

// textForms returns the value escaped for URLs and for JSON.
func textForms(value string) []string {
	query := url.QueryEscape(value)
	spaces := strings.ReplaceAll(query, "+", "%20")
	// JavaScript leaves these characters as they are.
	component := strings.NewReplacer("%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*").Replace(spaces)
	forms := []string{query, spaces, component, url.PathEscape(value)}
	for _, form := range forms {
		forms = append(forms, percentEscape.ReplaceAllStringFunc(form, strings.ToLower))
	}
	if !utf8.ValidString(value) {
		return forms
	}
	for _, html := range []bool{true, false} {
		var out bytes.Buffer
		encoder := json.NewEncoder(&out)
		encoder.SetEscapeHTML(html)
		if encoder.Encode(value) == nil {
			forms = append(forms, strings.TrimSuffix(strings.TrimPrefix(out.String(), `"`), "\"\n"))
		}
	}
	return forms
}

// base64Forms returns what the value becomes in base64, also as a part of longer data and broken into lines.
func base64Forms(value string) []string {
	var forms []string
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		whole := encoding.EncodeToString([]byte(value))
		forms = append(forms, whole)
		// Three bytes become four characters, so the bytes in front of the value shift its characters in one of three ways. The characters at both ends that also hold bits of a neighbor are left out.
		for before := range 3 {
			data := append(make([]byte, before), value...)
			forms = append(forms, encoding.EncodeToString(data)[(before*8+5)/6:len(data)*8/6])
		}
		for _, width := range []int{64, 76} {
			for line := range slices.Chunk([]byte(whole), width) {
				if len(whole) > width {
					forms = append(forms, string(line))
				}
			}
		}
	}
	return forms
}

// span is a part of a text.
type span struct{ start, end int }

// find returns the parts of text that belong to secrets, in order and with overlapping ones joined.
func (m *masker) find(text []byte) []span {
	var spans []span
	for i := 0; i+headSize <= len(text); i++ {
		head := binary.LittleEndian.Uint32(text[i:])
		if word, bit := headBit(head); m.heads[word]&bit == 0 {
			continue
		}
		for _, form := range m.forms[head] {
			if len(form) > len(text)-i || string(text[i:i+len(form)]) != form {
				continue
			}
			if last := len(spans) - 1; last >= 0 && i < spans[last].end {
				spans[last].end = max(spans[last].end, i+len(form))
			} else {
				spans = append(spans, span{i, i + len(form)})
			}
			break
		}
	}
	return spans
}

// mask returns the first size bytes of text without its secrets. The first covered bytes belong to a secret that was replaced already. The second result is how many bytes after size belong to a secret that is replaced now.
func (m *masker) mask(text []byte, size, covered int) (string, int) {
	var out strings.Builder
	at, rest := min(covered, size), max(covered-size, 0)
	for _, s := range m.find(text) {
		if s.start >= size {
			break
		}
		// What overlaps the covered bytes was replaced with them.
		if s.start >= covered {
			out.Write(text[at:s.start])
			out.WriteString(masked)
		}
		at, rest = max(at, min(s.end, size)), max(rest, s.end-size)
	}
	out.Write(text[at:size])
	return out.String(), rest
}

// text returns a short text without its secrets.
func (m *masker) text(text string) string {
	out, _ := m.mask([]byte(text), len(text), 0)
	return out
}
