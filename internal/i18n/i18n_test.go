package i18n

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCatalogsSayTheSame(t *testing.T) {
	tag := regexp.MustCompile(`<[^>]*>`)
	tags := func(text string) []string {
		found := tag.FindAllString(text, -1)
		slices.Sort(found)
		return found
	}
	want := slices.Sorted(maps.Keys(Chinese.Keys()))
	for _, lang := range All[1:] {
		keys := lang.Keys()
		if got := slices.Sorted(maps.Keys(keys)); !slices.Equal(got, want) {
			t.Errorf("%s has other texts than %s", lang, Chinese)
		}
		if both := len(catalogs[lang].Texts) + len(catalogs[lang].Patterns); both != len(keys) {
			t.Errorf("%s has %d texts twice", lang, both-len(keys))
		}
		for key := range catalogs[lang].Patterns {
			if len(Names(key)) == 0 {
				t.Errorf("%s: %q has no value, so it is no pattern", lang, key)
			}
		}
		for key, text := range keys {
			if text == "" {
				t.Errorf("%s: %q is empty", lang, key)
			}
			if !slices.Equal(Names(key), Names(text)) {
				t.Errorf("%s: %q has the values %q, want %q", lang, text, Names(text), Names(key))
			}
			if !slices.Equal(tags(key), tags(text)) {
				t.Errorf("%s: %q has the tags %q, want %q", lang, text, tags(text), tags(key))
			}
		}
	}
}

func TestMatch(t *testing.T) {
	for accept, want := range map[string]Lang{
		"":                                 English,
		"*":                                English,
		"not a language;;;":                English,
		"fr-FR,fr;q=0.9":                   English,
		"ja":                               Japanese,
		"ja-JP,ja;q=0.9,en-US;q=0.8":       Japanese,
		"zh-CN,zh;q=0.9,en;q=0.8":          Chinese,
		"zh-Hans-CN":                       Chinese,
		"en-GB,en;q=0.9,ja;q=0.8":          English,
		"fr-FR,fr;q=0.9,ja;q=0.8,en;q=0.7": Japanese,
	} {
		if got := Match(accept); got != want {
			t.Errorf("Match(%q) = %s, want %s", accept, got, want)
		}
	}
}

func TestT(t *testing.T) {
	for _, tc := range []struct {
		lang Lang
		text string
		args []any
		want string
	}{
		{English, "Delete {name}", []any{"app"}, "Delete app"},
		{Japanese, "Delete {name}", []any{"app"}, "app を削除"},
		{Japanese, "Delete {name}", []any{"{name}"}, "{name} を削除"},
		{Japanese, "No such text", nil, "No such text"},
		{Japanese, "No such {text}", []any{1}, "No such 1"},
		// A text that was stored with its values.
		{Chinese, "The build reached its limit of 30 minutes.", nil, "构建达到了 30 分钟的时长上限。"},
		{Japanese, "Rejected by noor-k: not yet.", nil, "noor-k さんが却下しました：not yet."},
		{Chinese, "Builds of this workspace are stopped: A payment is disputed.", nil, "此工作区的构建已停止：有付款存在争议。"},
		{Japanese, "This build waits, because the spending limit for free builds is reached until 2027-01-02 (UTC).", nil, "このビルドは待機中です：無料ビルドが支出の上限に達しました（2027-01-02 UTC まで）。"},
		{Chinese, "Starts again on 1 February, UTC", nil, "2月1日（UTC）重置"},
		// What a person or a program wrote stays as it is.
		{Japanese, "Plans and credits", nil, "Plans and credits"},
		{Japanese, "Delete the old builds", nil, "Delete the old builds"},
	} {
		if got := tc.lang.Plain(tc.text, tc.args...); got != tc.want {
			t.Errorf("%s: T(%q, %q) = %q, want %q", tc.lang, tc.text, tc.args, got, tc.want)
		}
	}
}

func TestRichEscapesValues(t *testing.T) {
	for _, lang := range All {
		got := string(lang.Rich(`<b class="ink">{name}</b> plan`, `<script>"`))
		if want := `<b class="ink">&lt;script&gt;&#34;</b>`; got[:len(want)] != want {
			t.Errorf("%s: %s", lang, got)
		}
	}
}

func TestDate(t *testing.T) {
	at := time.Date(2027, 2, 1, 9, 5, 0, 0, time.UTC)
	for layout, want := range map[string][3]string{
		"2 January 2006":    {"1 February 2027", "2027年2月1日", "2027年2月1日"},
		"2 Jan, 15:04":      {"1 Feb, 09:05", "2月1日 09:05", "2月1日 09:05"},
		"Monday, 2 January": {"Monday, 1 February", "2月1日 星期一", "2月1日（月）"},
		"15:04":             {"09:05", "09:05", "09:05"},
	} {
		for i, lang := range All {
			if got := lang.Date(at, layout); got != want[i] {
				t.Errorf("%s: %q = %q, want %q", lang, layout, got, want[i])
			}
		}
	}
}

func TestSpacesFollowTheValues(t *testing.T) {
	for _, test := range []struct {
		lang        Lang
		text, value string
		want        string
	}{
		{Japanese, "{value} に終了", "2027年1月5日", "2027年1月5日に終了"},
		{Japanese, "{value} に終了", "v2", "v2\u00a0に終了"},
		{Chinese, "更换{value}", "Android 密钥库", "更换 Android 密钥库"},
		{Chinese, "更换 {value}", "证书", "更换证书"},
		{Chinese, "共 {value}。", "$15", "共 $15。"},
		{English, "Replace {value}", "证书", "Replace 证书"},
	} {
		if got := patternOf(test.text).fill(func(string) string { return test.value }, test.lang); got != test.want {
			t.Errorf("%s: %q with %q is %q, want %q", test.lang, test.text, test.value, got, test.want)
		}
	}
	if got := Japanese.T("Sign in to NSGo Cloud"); strings.Contains(got, "Cloud に") {
		t.Errorf("a line can end before the particle of %q", got)
	}
}
