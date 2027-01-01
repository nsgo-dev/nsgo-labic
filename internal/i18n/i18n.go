// Package i18n translates what people read. The English text is the key, in templates and in code, and the catalogs in locales have the other languages. Texts that were stored or sent in English, such as the reason of a failed build, are translated when they are shown.
package i18n

import (
	"cmp"
	"embed"
	"fmt"
	"html"
	"html/template"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
	"golang.org/x/text/language"
)

// Lang is a language of the website: its BCP 47 tag.
type Lang string

const (
	English  Lang = "en"
	Chinese  Lang = "zh-Hans"
	Japanese Lang = "ja"
)

// All are the languages in the order of the menu. The first one is for everybody whose language is missing.
var All = []Lang{English, Chinese, Japanese}

// Name is what the language calls itself.
func (l Lang) Name() string {
	return map[Lang]string{English: "English", Chinese: "简体中文", Japanese: "日本語"}[l]
}

// Path is the first part of the addresses of public pages in the language. English has none.
func (l Lang) Path() string {
	if l == English {
		return ""
	}
	return "/" + strings.ToLower(string(l))
}

// Parse returns the language with the tag.
func Parse(tag string) (Lang, bool) {
	lang := Lang(tag)
	return lang, slices.Contains(All, lang)
}

var matcher = language.NewMatcher(tags())

func tags() []language.Tag {
	out := make([]language.Tag, len(All))
	for i, lang := range All {
		out[i] = language.MustParse(string(lang))
	}
	return out
}

// Match picks the language for the header Accept-Language.
func Match(accept string) Lang {
	wanted, _, err := language.ParseAcceptLanguage(accept)
	if err != nil || len(wanted) == 0 {
		return English
	}
	_, at, confidence := matcher.Match(wanted...)
	if confidence == language.No {
		return English
	}
	return All[at]
}

//go:embed locales/*.yaml
var files embed.FS

// pattern is a text with values in it, such as "Queued behind {n} builds".
type pattern struct {
	// literals surround the values: there is one more of them.
	literals []string
	names    []string
	weight   int
}

// catalog is a file in locales.
type catalog struct {
	// Texts are found by their key alone.
	Texts map[string]string `yaml:"texts"`
	// Patterns are also found by an English text that has its values already. Keep a key out of them that could match what a person wrote.
	Patterns map[string]string `yaml:"patterns"`
	// order has the keys of Patterns, the most specific first.
	order []string
}

func (c catalog) lookup(key string) (string, bool) {
	text, ok := c.Texts[key]
	if !ok {
		text, ok = c.Patterns[key]
	}
	return text, ok
}

var (
	catalogs = load()
	parsed   = map[string]pattern{}
)

// placeholder is {name}, or {name!} for a value that is a text to translate itself.
var placeholder = regexp.MustCompile(`\{[a-zA-Z][a-zA-Z0-9]*!?\}`)

func parse(text string) pattern {
	p := pattern{}
	at := 0
	for _, span := range placeholder.FindAllStringIndex(text, -1) {
		p.literals = append(p.literals, text[at:span[0]])
		p.names = append(p.names, text[span[0]+1:span[1]-1])
		p.weight += span[0] - at
		at = span[1]
	}
	p.literals = append(p.literals, text[at:])
	p.weight += len(text) - at
	return p
}

func load() map[Lang]catalog {
	out := map[Lang]catalog{}
	for _, lang := range All {
		if lang == English {
			continue
		}
		source, err := files.ReadFile("locales/" + string(lang) + ".yaml")
		if err != nil {
			panic(err)
		}
		var c catalog
		if err := yaml.Unmarshal(source, &c); err != nil {
			panic(fmt.Errorf("locales/%s.yaml: %w", lang, err))
		}
		if lang == Japanese {
			for _, texts := range []map[string]string{c.Texts, c.Patterns} {
				for key, text := range texts {
					texts[key] = beforeParticle.ReplaceAllString(text, "$1\u00a0$2")
				}
			}
		}
		c.order = slices.SortedFunc(maps.Keys(c.Patterns), func(a, b string) int {
			return cmp.Or(cmp.Compare(parse(b).weight, parse(a).weight), cmp.Compare(a, b))
		})
		out[lang] = c
	}
	return out
}

func init() {
	for _, c := range catalogs {
		for _, texts := range []map[string]string{c.Texts, c.Patterns} {
			for key, text := range texts {
				parsed[key], parsed[text] = parse(key), parse(text)
			}
		}
	}
}

func patternOf(text string) pattern {
	if p, ok := parsed[text]; ok {
		return p
	}
	return parse(text)
}

// match takes the values out of a text. Each value is as short as the text after it allows, and {n} is a number.
func (p pattern) match(text string) ([]string, bool) {
	rest, ok := strings.CutPrefix(text, p.literals[0])
	if !ok {
		return nil, false
	}
	last := len(p.literals) - 1
	values := make([]string, 0, last)
	for i := 1; i < last; i++ {
		// Two values that touch cannot be told apart.
		at := strings.Index(rest, p.literals[i])
		if at <= 0 || p.literals[i] == "" {
			return nil, false
		}
		values = append(values, rest[:at])
		rest = rest[at+len(p.literals[i]):]
	}
	value, ok := strings.CutSuffix(rest, p.literals[last])
	if !ok || value == "" {
		return nil, false
	}
	values = append(values, value)
	for i, name := range p.names {
		if name == "n" && strings.Trim(values[i], "0123456789,") != "" {
			return nil, false
		}
	}
	return values, true
}

func (p pattern) fill(value func(name string) string, lang Lang) string {
	out := p.literals[0]
	for i, name := range p.names {
		out = lang.join(lang.join(out, value(name)), p.literals[i+1])
	}
	return out
}

// join puts two parts of a text together. Chinese and Japanese have a space between their own characters and Latin ones, and none between two of their own, whatever the value is.
func (l Lang) join(before, after string) string {
	if l == English || before == "" || after == "" {
		return before + after
	}
	left, right := strings.TrimRight(before, blanks), strings.TrimLeft(after, blanks)
	last, _ := utf8.DecodeLastRuneInString(left)
	first, _ := utf8.DecodeRuneInString(right)
	switch {
	case wide(last) && wide(first):
		return left + right
	case wide(last) && latin(first), latin(last) && wide(first):
		return left + space(l, last, first) + right
	}
	return before + after
}

// blanks are the spaces between words, the one that keeps a line together included.
const blanks = " \u00a0"

// wide reports whether a character is a Chinese or Japanese one. Their punctuation is not, as it has its own room.
func wide(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana) || r == 'ー'
}

func latin(r rune) bool { return r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)) }

// space is what stands between two characters. A particle of Japanese stays on the line of the word before it.
func space(lang Lang, before, after rune) string {
	if lang == Japanese && !wide(before) && unicode.Is(unicode.Hiragana, after) {
		return "\u00a0"
	}
	return " "
}

// beforeParticle is a space between something that is not Japanese and a particle.
var beforeParticle = regexp.MustCompile(`([a-zA-Z0-9.)>}]) (\p{Hiragana})`)

// find returns the translation of a text and the values in it by name.
func (l Lang) find(text string, args []any) (string, map[string]any) {
	values := map[string]any{}
	for i, name := range patternOf(text).names {
		if i < len(args) {
			values[name] = args[i]
		}
	}
	c, ok := catalogs[l]
	if !ok {
		return text, values
	}
	if translated, ok := c.lookup(text); ok {
		return translated, values
	}
	if len(args) > 0 {
		return text, values
	}
	for _, key := range c.order {
		p := parsed[key]
		found, ok := p.match(text)
		if !ok {
			continue
		}
		for i, name := range p.names {
			values[name] = found[i]
		}
		return c.Patterns[key], values
	}
	return text, nil
}

// T returns the text in the language. The args are the values of its placeholders in the order of the English text. Without args, an English text that has its values already is found by what surrounds them. A text without a translation stays English.
func (l Lang) T(text string, args ...any) string {
	translated, values := l.find(text, args)
	if len(values) == 0 {
		return translated
	}
	return patternOf(translated).fill(func(name string) string {
		value, ok := values[name]
		if !ok {
			return "{" + name + "}"
		}
		return l.value(name, value)
	}, l)
}

// Plain is T for text that no browser lays out, such as a message by email: all its spaces are ordinary ones.
func (l Lang) Plain(text string, args ...any) string {
	return strings.ReplaceAll(l.T(text, args...), "\u00a0", " ")
}

// Rich is T for a text with markup in it. Values are escaped unless they are template.HTML.
func (l Lang) Rich(text string, args ...any) template.HTML {
	translated, values := l.find(text, args)
	return template.HTML(patternOf(translated).fill(func(name string) string {
		if markup, ok := values[name].(template.HTML); ok {
			return string(markup)
		}
		return html.EscapeString(l.value(name, values[name]))
	}, l))
}

func (l Lang) value(name string, value any) string {
	text := fmt.Sprint(value)
	if l == English {
		return text
	}
	if strings.HasSuffix(name, "!") {
		return l.T(text)
	}
	return l.redate(text)
}

// The layouts of dates in English and in the languages that write the year first.
var layouts = []struct{ english, other string }{
	{"2 January 2006", "2006年1月2日"}, {"2 Jan 2006", "2006年1月2日"}, {"2 January", "1月2日"}, {"2 Jan", "1月2日"},
	{"2 Jan, 15:04", "1月2日 15:04"}, {"2 Jan 2006, 15:04 UTC", "2006年1月2日 15:04 UTC"}, {"2 January 2006, 15:04 UTC", "2006年1月2日 15:04 UTC"},
}

// Date writes a time in one of the English layouts as the language does.
func (l Lang) Date(t time.Time, english string) string {
	if l != English {
		if english == "Monday, 2 January" {
			return l.weekday(t)
		}
		for _, layout := range layouts {
			if layout.english == english {
				return t.Format(layout.other)
			}
		}
	}
	return t.Format(english)
}

func (l Lang) weekday(t time.Time) string {
	if l == Japanese {
		return t.Format("1月2日") + "（" + string([]rune("日月火水木金土")[t.Weekday()]) + "）"
	}
	return t.Format("1月2日") + " 星期" + string([]rune("日一二三四五六")[t.Weekday()])
}

// redate rewrites a value that is an English date.
func (l Lang) redate(text string) string {
	if text == "" || text[0] < '0' || text[0] > '9' || !strings.Contains(text, " ") {
		return text
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout.english, text); err == nil {
			return t.Format(layout.other)
		}
	}
	return text
}

// Keys returns the English texts of a catalog with their translations, for tests.
func (l Lang) Keys() map[string]string {
	keys := maps.Clone(catalogs[l].Texts)
	maps.Copy(keys, catalogs[l].Patterns)
	return keys
}

// Names returns the names of the values in a text, sorted, for tests.
func Names(text string) []string {
	names := slices.Clone(parse(text).names)
	slices.Sort(names)
	return names
}
