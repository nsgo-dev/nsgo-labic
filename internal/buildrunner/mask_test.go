package buildrunner

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/signing"
)

func jsonText(t *testing.T, value string) string {
	t.Helper()
	out, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Trim(string(out), `"`)
}

func TestMaskerHidesEveryForm(t *testing.T) {
	const special = `p@ss <w>/ö"rd!`
	pem := "-----BEGIN KEY-----\n" + strings.Repeat("QUJDREVGR0hJSktMTU5P\n", 8) + "-----END KEY-----\n"
	std := base64.StdEncoding.EncodeToString
	m := newMasker([]string{"token", "secret-token", "secret-token-long", "abcdef", "defghi", special, pem, "\x01\x00\x02\xff\xfe\x03\x04\x05", " spaced-value \n"})
	for _, tc := range []struct{ name, in, want string }{
		{"no secret", "nothing to hide", "nothing to hide"},
		{"a value that is too short stays", "a token", "a token"},
		{"a value and one that it starts", "secret-token-long secret-token secret-to", "[masked] [masked] secret-to"},
		{"values that overlap", "xabcdefghix", "x[masked]x"},
		{"values side by side", "abcdefabcdef", "[masked][masked]"},
		{"trimmed", "-spaced-value-", "-[masked]-"},
		{"query", "?p=" + url.QueryEscape(special) + "&x=1", "?p=[masked]&x=1"},
		{"path", "/" + url.PathEscape(special) + "/", "/[masked]/"},
		{"encodeURIComponent", "?p=p%40ss%20%3Cw%3E%2F%C3%B6%22rd!&x", "?p=[masked]&x"},
		{"lower hex", "?p=" + strings.ToLower(url.QueryEscape(special)), "?p=[masked]"},
		{"json", `{"p":"` + jsonText(t, special) + `"}`, `{"p":"[masked]"}`},
		{"json without html", `{"p":"p@ss <w>/ö\"rd!"}`, `{"p":"[masked]"}`},
		{"json of lines", `"` + jsonText(t, pem) + `"`, `"[masked]"`},
		{"base64", std([]byte(special)) + ".", "[masked]."},
		{"base64 for URLs", base64.URLEncoding.EncodeToString([]byte("\x01\x00\x02\xff\xfe\x03\x04\x05")), "[masked]"},
		{"base64 without padding", base64.RawStdEncoding.EncodeToString([]byte("secret-token")), "[masked]"},
		{"base64 of lines", std([]byte(pem)), "[masked]"},
		{"a line of a value", "> QUJDREVGR0hJSktMTU5P", "> [masked]"},
	} {
		if got := m.text(tc.in); got != tc.want {
			t.Errorf("%s: %q became %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
	// The token of a clone is inside the base64 of a Basic header.
	for before := range 6 {
		header := std([]byte("x-access-token:"[:before+9] + "secret-token" + "@tail"))
		masked := m.text(header)
		if !strings.Contains(masked, "[masked]") || len(masked) > len(header)-len("c2VjcmV0LXR")+len("[masked]") {
			t.Errorf("after %d bytes, %q became %q", before+9, header, masked)
		}
	}
	// base64 -w 76 and openssl break their output into lines.
	for _, width := range []int{64, 76} {
		text := std([]byte(pem))
		for len(text) > 0 {
			line := text[:min(width, len(text))]
			text = text[len(line):]
			if got := m.text(line); got != "[masked]" {
				t.Errorf("a line of %d characters became %q", width, got)
			}
		}
	}
}

func logText(w *logWriter) string {
	var lines []string
	for batch := w.take(true); len(batch) > 0; batch = w.take(true) {
		lines = append(lines, batch...)
	}
	return strings.Join(lines, "|")
}

func TestLogsMaskSecretsAcrossWrites(t *testing.T) {
	const secret = "correct horse battery"
	spec := Spec{SourceToken: "source-token", Secrets: []Secret{{Kind: SecretEnv, Name: "NSGO_A", Value: []byte(secret)}, {Kind: SecretEnv, Name: "NSGO_PIN", Value: []byte("1234")}}, Signing: []signing.Credential{{Kind: signing.AndroidKeystore, Password: "abc"}}}
	text := "a " + secret + " b\nc source-token d session-token\r\n"
	for at := range len(text) {
		w := newLogWriter(spec, "session-token")
		w.Write([]byte(text[:at]))
		w.Write([]byte(text[at:]))
		if got := logText(w); got != "a [masked] b|c [masked] d [masked]" {
			t.Fatalf("split at %d: %q", at, got)
		}
	}
	w := newLogWriter(spec)
	w.Write([]byte("correct ho\x00rse battery\n"))
	if got := logText(w); got != "[masked]" {
		t.Errorf("a zero byte inside a secret: %q", got)
	}
	if got := strings.Join(shortSecrets(spec), "|"); got != "NSGO_PIN|a password of android_keystore" {
		t.Errorf("short secrets = %q", got)
	}
}

// A line that never ends is cut into parts, and a secret can lie on a cut.
func TestLogsMaskSecretsAcrossParts(t *testing.T) {
	const secret = "correct-horse-battery"
	spec := Spec{Secrets: []Secret{{Name: "NSGO_A", Value: []byte(secret)}, {Name: "NSGO_B", Value: []byte("battery-staple")}}}
	for _, tc := range []struct{ name, secret string }{{"one", secret}, {"two that overlap", "correct-horse-battery-staple"}} {
		for before := chunkSize - len(tc.secret) - 1; before <= chunkSize+1; before++ {
			m := newLogWriter(spec)
			// The mask itself is the subject here, so nothing cuts the lines short.
			text := []byte(strings.Repeat(".", before) + tc.secret + strings.Repeat(".", 2*chunkSize))
			first, covered := m.mask.mask(text, chunkSize, 0)
			second, _ := m.mask.mask(text[chunkSize:], len(text)-chunkSize, covered)
			got := first + second
			if want := strings.Repeat(".", before) + "[masked]" + strings.Repeat(".", 2*chunkSize); got != want {
				t.Fatalf("%s after %d bytes: %d bytes, want %d", tc.name, before, len(got), len(want))
			}
		}
	}
	// The end of a secret is the start of a part, which is what a line keeps. One of the writes ends inside the secret.
	for _, step := range []int{1000, 7777, chunkSize + 2, 3 * chunkSize} {
		w := newLogWriter(spec)
		text := []byte(strings.Repeat(".", chunkSize-3) + secret + "\nnext\n")
		text = append(text, strings.Repeat(".", chunkSize-3)+secret+strings.Repeat("_", chunkSize)...)
		for part := range bytes.Lines(text) {
			for len(part) > 0 {
				n := min(step, len(part))
				w.Write(part[:n])
				part = part[n:]
			}
		}
		for line := range strings.SplitSeq(logText(w), "|") {
			if strings.Contains(line, "horse") || strings.Contains(line, "rect-") || strings.Contains(line, "battery") {
				t.Fatalf("written by %d bytes, a part has the rest of the secret: %.60q", step, line)
			}
		}
	}
}

func BenchmarkLogMask(b *testing.B) {
	random := rand.New(rand.NewPCG(1, 2))
	file := make([]byte, 48<<10)
	for i := range file {
		file[i] = byte(random.Uint32())
	}
	spec := Spec{Secrets: []Secret{{Value: file}, {Value: []byte("NSGO-secret-value")}, {Value: []byte(strings.Repeat("a line of a key\n", 200))}}}
	var output bytes.Buffer
	for i := range 20000 {
		fmt.Fprintf(&output, "compiling github.com/example/module/v%d/internal/package_%d.go with -secure flags\n", i%7, i)
	}
	b.Run("prepare", func(b *testing.B) {
		for b.Loop() {
			newLogWriter(spec)
		}
	})
	b.Run("write", func(b *testing.B) {
		b.SetBytes(int64(output.Len()))
		mask := newLogWriter(spec).mask
		for b.Loop() {
			w := &logWriter{mask: mask}
			w.Write(output.Bytes())
		}
	})
}
