package main

import (
	"slices"
	"testing"
	"time"
)

func TestRussianNames(t *testing.T) {
	for raw, want := range map[string]string{"ljujdjh": "договор", "jnxtn": "отчет", "cxtns": "счеты", "z": "я", "я": "z"} {
		if swapLayout(raw) != want {
			t.Error(raw, swapLayout(raw))
		}
	}
	for raw, want := range map[string]string{"dogovor": "договор", "akt": "акт", "foto": "фото", "photo": "фото", "otchet": "отчет", "schet": "счет", "pasport": "паспорт", "spravka": "справка", "prezentaciya": "презентация"} {
		if !slices.Contains(searchVariants(raw), want) || !slices.Contains(searchVariants(want), raw) {
			t.Error(raw, searchVariants(raw), searchVariants(want))
		}
	}
	for _, raw := range []string{"report", "invoice", "config", "readme"} {
		if ok, direct := compileNames(raw, time.Time{}).match(raw+".txt", time.Time{}); !ok || !direct {
			t.Error(raw)
		}
	}
	for raw, want := range map[string]string{"договора": "договор", "договору": "договор", "договоры": "договор", "договоров": "договор", "отчёты": "отчет", "отчёта": "отчет", "отчете": "отчет", "фотографии": "фот", "фотки": "фот", "акта": "акт", "акты": "акт", "актов": "акт"} {
		if ruStem(raw) != want {
			t.Error(raw, ruStem(raw))
		}
	}
	for raw, ext := range map[string]string{"фотки": ".heic", "таблица": ".ods", "презентация": ".pptx", "документы": ".pdf", "архив": ".7z", "видео": ".mov"} {
		f := compileNames(raw, time.Time{})
		if ok, _ := f.match("abc"+ext, time.Time{}); !ok {
			t.Error(raw)
		}
		if ok, _ := f.match("abc.ini", time.Time{}); ok {
			t.Error(raw)
		}
	}
}
func TestRussianCalendar(t *testing.T) {
	zone := time.FixedZone("local", 3*3600)
	now := time.Date(2026, 1, 1, 13, 45, 0, 0, zone)
	for q, want := range map[string]string{"сегодня": "2026-01-01/2026-01-02", "вчера": "2025-12-31/2026-01-01", "вчерашний": "2025-12-31/2026-01-01", "позавчера": "2025-12-30/2025-12-31", "на этой неделе": "2025-12-29/2026-01-05", "на прошлой неделе": "2025-12-22/2025-12-29", "в этом месяце": "2026-01-01/2026-02-01", "в прошлом месяце": "2025-12-01/2026-01-01"} {
		f := compileNames("фотки "+q, now)
		if f.since.Format(time.DateOnly)+"/"+f.until.Add(time.Nanosecond).Format(time.DateOnly) != want || f.since.Location() != zone || f.since.Hour() != 0 {
			t.Error(q, f)
		}
		for _, d := range []time.Time{f.since, f.until, f.since.Add(-1), f.until.Add(1)} {
			if ok, _ := f.match("test.jpg", d); ok != (d == f.since || d == f.until) {
				t.Error(q, d)
			}
		}
	}
}
