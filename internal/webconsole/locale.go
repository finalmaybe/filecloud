package webconsole

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"path"
	"time"

	"golang.org/x/text/language"
)

type locale struct {
	tag      string
	messages map[string]string
	shell    *template.Template
}

func (l *locale) text(source string) string {
	if translated, ok := l.messages[source]; ok {
		return translated
	}
	return source
}

func (l *locale) format(source string, args ...any) string {
	return fmt.Sprintf(l.text(source), args...)
}

func loadLocales() (map[string]*locale, error) {
	en := make(map[string]string)
	for _, name := range []string{"locales/templates.en.json", "locales/server.en.json"} {
		data, err := files.ReadFile(name)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &en); err != nil {
			return nil, fmt.Errorf("load %s: %w", name, err)
		}
	}
	locales := map[string]*locale{"zh": {tag: "zh-CN"}, "en": {tag: "en", messages: en}}
	for _, l := range locales {
		shell, err := template.New("shell.html").Funcs(template.FuncMap{
			"locale": func() string { return l.tag }, "t": l.text, "tf": l.format,
			"unixTime":  func(s int64) string { return time.Unix(s, 0).UTC().Format(time.RFC3339) },
			"visitTime": func(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339) },
			"byteSize":  byteSize, "versionRow": versionRow, "pathBase": path.Base,
			"pathDir": path.Dir, "rowNumber": func(i int) int { return i + 1 },
		}).ParseFS(files, "*.html")
		if err != nil {
			return nil, err
		}
		l.shell = shell
	}
	return locales, nil
}

type localeKey struct{}

func (c *console) locale(r *http.Request) *locale {
	if selected, ok := r.Context().Value(localeKey{}).(*locale); ok {
		return selected
	}
	tags, _, _ := language.ParseAcceptLanguage(r.Header.Get("Accept-Language"))
	for _, tag := range tags {
		base, _, _ := tag.Raw()
		if l := c.locales[base.String()]; l != nil {
			return l
		}
	}
	return c.locales["zh"]
}

func (c *console) httpError(w http.ResponseWriter, r *http.Request, message string, status int) {
	l := c.locale(r)
	w.Header().Set("Content-Language", l.tag)
	http.Error(w, l.text(message), status)
}
