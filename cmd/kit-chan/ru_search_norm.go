package main

import (
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

func searchFold(s string) string { return strings.ReplaceAll(strings.ToLower(s), "ё", "е") }

const latinKeys = "qwertyuiop[]asdfghjkl;'zxcvbnm,."
const russianKeys = "йцукенгшщзхъфывапролджэячсмитьбю"

func swapLayout(s string) string {
	return strings.Map(func(r rune) rune {
		if i := strings.IndexRune(latinKeys, r); i >= 0 {
			return []rune(russianKeys)[i]
		}
		if i := strings.IndexRune(russianKeys, r); i >= 0 {
			return rune(latinKeys[i/2])
		}
		return r
	}, strings.ToLower(s))
}

var toLatin, toRussian = func() (*strings.Replacer, *strings.Replacer) {
	var forward, reverse []string
	reverse = []string{"photo", "фото", "sch", "сч", "ts", "ц", "yo", "е", "yu", "ю", "ya", "я", "kh", "х"}
	letters := strings.Fields("a b v g d e zh z i j k l m n o p r s t u f h c ch sh shch '' y ' eh ju ja")
	for _, n := range []int{4, 2, 1} {
		for i, l := range letters {
			if len(l) == n {
				r := string(rune('а' + i))
				forward = append(forward, r, l)
				reverse = append(reverse, l, r)
			}
		}
	}
	return strings.NewReplacer(forward...), strings.NewReplacer(reverse...)
}()

func ruStem(s string) string {
	s = searchFold(s)
	switch s {
	case "фото", "фотка", "фотки", "фоток", "фотографии", "фотографий", "фотография":
		return "фот"
	}
	for _, end := range []string{"ами", "ями", "ов", "ев", "ам", "ям", "ах", "ях", "ом", "ем", "ы", "а", "у", "е", "и", "я", "ю"} {
		if base, ok := strings.CutSuffix(s, end); ok && utf8.RuneCountInString(base) >= 3 {
			return base
		}
	}
	return s
}

var searchWord = regexp.MustCompile(`[a-zа-яё]+`)

func searchVariants(raw string) []string {
	s := searchFold(raw)
	out := []string{s}
	add := func(v string) {
		if v == "" {
			return
		}
		for _, x := range out {
			if v == x {
				return
			}
		}
		out = append(out, v)
	}
	// Keep extensions and glob punctuation intact.
	ext := filepath.Ext(s)
	if strings.ContainsAny(ext, "*?[]") {
		ext = ""
	}
	base := strings.TrimSuffix(s, ext)
	for _, convert := range []func(string) string{swapLayout, toRussian.Replace, func(v string) string { return v }} {
		v := searchWord.ReplaceAllStringFunc(base, convert)
		add(v + ext)
		stem := searchWord.ReplaceAllStringFunc(v, ruStem)
		add(stem + ext)
		for _, word := range []string{v, stem} {
			lat := toLatin.Replace(word)
			add(lat + ext)
			add(strings.NewReplacer("ja", "ya", "ju", "yu", "shch", "sch").Replace(lat) + ext)
			if word == "счет" {
				add("schet" + ext)
			}
			if word == "фото" || word == "фот" {
				add("photo" + ext)
			}
		}
	}
	return out
}

var fileCategories = []struct{ words, exts string }{
	{"фотки фотографии фото картинки снимки изображения фотка картинка снимок изображение", ".jpg .jpeg .png .webp .heic .bmp"},
	{"таблица таблицы таблицу эксель excel", ".xlsx .xls .csv .ods"},
	{"презентация презентации презентацию слайды", ".pptx .ppt .odp"},
	{"документ документы ворд word текст", ".docx .doc .pdf .rtf .odt"},
	{"архив архивы зип", ".zip .rar .7z"},
	{"видео ролик ролики запись", ".mp4 .mov .mkv .avi"},
}

func categoryExtensions(word string) string {
	for _, c := range fileCategories {
		if slicesContainsWord(c.words, searchFold(word)) {
			return c.exts
		}
	}
	return ""
}
func slicesContainsWord(list, word string) bool {
	return word != "" && !strings.Contains(word, " ") && strings.Contains(" "+list+" ", " "+word+" ")
}

var datePhrase = regexp.MustCompile(`(?:^|\s)(сегодня|позавчера|вчерашн(?:ий|яя|ее|ие|юю)|вчера|на этой неделе|на прошлой неделе|в этом месяце|в прошлом месяце)(?:\s|$)`)

func searchDates(s string, now time.Time) (string, time.Time, time.Time) {
	m := datePhrase.FindStringSubmatch(searchFold(s))
	if m == nil {
		return s, time.Time{}, time.Time{}
	}
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	start, end := day, day.AddDate(0, 0, 1)
	switch m[1] {
	case "сегодня":
	case "позавчера":
		start, end = day.AddDate(0, 0, -2), day.AddDate(0, 0, -1)
	case "на этой неделе", "на прошлой неделе":
		start = day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
		if m[1] == "на прошлой неделе" {
			start = start.AddDate(0, 0, -7)
		}
		end = start.AddDate(0, 0, 7)
	case "в этом месяце", "в прошлом месяце":
		start = day.AddDate(0, 0, 1-day.Day())
		if m[1] == "в прошлом месяце" {
			start = start.AddDate(0, -1, 0)
		}
		end = start.AddDate(0, 1, 0)
	default:
		start, end = day.AddDate(0, 0, -1), day
	}
	return strings.TrimSpace(strings.Replace(searchFold(s), m[0], " ", 1)), start, end.Add(-time.Nanosecond)
}

type nameFilter struct {
	terms        [][]string
	extensions   string
	since, until time.Time
}

func compileNames(query string, now time.Time) nameFilter {
	q, since, until := searchDates(query, now)
	f := nameFilter{since: since, until: until}
	for _, w := range strings.Fields(q) {
		if ext := categoryExtensions(w); ext != "" {
			f.extensions = ext
			continue
		}
		f.terms = append(f.terms, searchVariants(w))
	}
	return f
}
func (f nameFilter) match(name string, modified time.Time) (bool, bool) {
	if !f.since.IsZero() && (modified.Before(f.since) || modified.After(f.until)) {
		return false, false
	}
	name = searchFold(name)
	if f.extensions != "" && !slicesContainsWord(f.extensions, filepath.Ext(name)) {
		return false, false
	}
	direct := true
	for _, variants := range f.terms {
		ok := false
		for i, v := range variants {
			if strings.Contains(name, v) {
				ok = true
				direct = direct && i == 0
				break
			}
		}
		if !ok {
			return false, false
		}
	}
	return true, direct
}
