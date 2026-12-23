package calendar

import (
	"slices"
	"strings"
	"time"
)

// State ist ein Bundesland.
type State struct{ Code, Name string }

var States = []State{
	{"BW", "Baden-Württemberg"}, {"BY", "Bayern"}, {"BE", "Berlin"}, {"BB", "Brandenburg"},
	{"HB", "Bremen"}, {"HH", "Hamburg"}, {"HE", "Hessen"}, {"MV", "Mecklenburg-Vorpommern"},
	{"NI", "Niedersachsen"}, {"NW", "Nordrhein-Westfalen"}, {"RP", "Rheinland-Pfalz"}, {"SL", "Saarland"},
	{"SN", "Sachsen"}, {"ST", "Sachsen-Anhalt"}, {"SH", "Schleswig-Holstein"}, {"TH", "Thüringen"},
}

func ValidState(code string) bool {
	return slices.ContainsFunc(States, func(s State) bool { return s.Code == code })
}

// NamedDay ist ein Feiertag oder ein besonderer Tag.
type NamedDay struct {
	Date time.Time
	Name string
}

// easter berechnet den Ostersonntag (Gaußsche Osterformel nach Butcher).
func easter(year int) time.Time {
	a, b, c := year%19, year/100, year%100
	d, e := b/4, b%4
	g := (b - (b+8)/25 + 1) / 3
	h := (19*a + b - d - g + 15) % 30
	i, k := c/4, c%4
	l := (32 + 2*e + 2*i - h - k) % 7
	m := (a + 11*h + 22*l) / 451
	n := h + l - 7*m + 114
	return date(year, time.Month(n/31), n%31+1)
}

// advent liefert den vierten Advent, den letzten Sonntag vor Weihnachten.
func advent(year int) time.Time {
	eve := date(year, time.December, 24)
	return eve.AddDate(0, 0, -int(eve.Weekday()))
}

// Holidays liefert die gesetzlichen Feiertage nach heutigem Recht. Ohne
// Bundesland sind es nur die bundesweiten.
func Holidays(year int, state string) []NamedDay {
	sunday := easter(year)
	var days []NamedDay
	add := func(t time.Time, name, states string) {
		if states == "" || state != "" && slices.Contains(strings.Fields(states), state) {
			days = append(days, NamedDay{t, name})
		}
	}
	add(date(year, 1, 1), "Neujahr", "")
	add(date(year, 1, 6), "Heilige Drei Könige", "BW BY ST")
	add(date(year, 3, 8), "Internationaler Frauentag", "BE MV")
	add(sunday.AddDate(0, 0, -2), "Karfreitag", "")
	add(sunday, "Ostersonntag", "BB")
	add(sunday.AddDate(0, 0, 1), "Ostermontag", "")
	add(date(year, 5, 1), "Tag der Arbeit", "")
	add(sunday.AddDate(0, 0, 39), "Christi Himmelfahrt", "")
	add(sunday.AddDate(0, 0, 49), "Pfingstsonntag", "BB")
	add(sunday.AddDate(0, 0, 50), "Pfingstmontag", "")
	add(sunday.AddDate(0, 0, 60), "Fronleichnam", "BW BY HE NW RP SL")
	// In Bayern gilt er nur in überwiegend katholischen Gemeinden.
	add(date(year, 8, 15), "Mariä Himmelfahrt", "BY SL")
	add(date(year, 9, 20), "Weltkindertag", "TH")
	add(date(year, 10, 3), "Tag der Deutschen Einheit", "")
	add(date(year, 10, 31), "Reformationstag", "BB HB HH MV NI SN ST SH TH")
	add(date(year, 11, 1), "Allerheiligen", "BW BY NW RP SL")
	add(advent(year).AddDate(0, 0, -32), "Buß- und Bettag", "SN")
	add(date(year, 12, 25), "1. Weihnachtsfeiertag", "")
	add(date(year, 12, 26), "2. Weihnachtsfeiertag", "")
	// Einmalige Feiertage in Berlin
	switch year {
	case 2025:
		add(date(year, 5, 8), "Tag der Befreiung", "BE")
	case 2028:
		add(date(year, 6, 17), "75. Jahrestag des Volksaufstands", "BE")
	}
	return days
}

// SpecialDays liefert bekannte Tage, die keine gesetzlichen Feiertage sind.
func SpecialDays(year int) []NamedDay {
	sunday, fourth := easter(year), advent(year)
	return []NamedDay{
		{date(year, 2, 14), "Valentinstag"},
		{sunday.AddDate(0, 0, -48), "Rosenmontag"},
		{sunday.AddDate(0, 0, -46), "Aschermittwoch"},
		{nthWeekday(year, time.March, time.Sunday, -1), "Beginn der Sommerzeit"},
		{sunday, "Ostersonntag"},
		{nthWeekday(year, time.May, time.Sunday, 2), "Muttertag"},
		{sunday.AddDate(0, 0, 39), "Vatertag"},
		{sunday.AddDate(0, 0, 49), "Pfingstsonntag"},
		{nthWeekday(year, time.October, time.Sunday, -1), "Ende der Sommerzeit"},
		{date(year, 10, 31), "Halloween"},
		{date(year, 11, 11), "Martinstag"},
		{fourth.AddDate(0, 0, -35), "Volkstrauertag"},
		{fourth.AddDate(0, 0, -28), "Totensonntag"},
		{fourth.AddDate(0, 0, -21), "1. Advent"},
		{fourth.AddDate(0, 0, -14), "2. Advent"},
		{fourth.AddDate(0, 0, -7), "3. Advent"},
		{fourth, "4. Advent"},
		{date(year, 12, 6), "Nikolaus"},
		{date(year, 12, 24), "Heiligabend"},
		{date(year, 12, 31), "Silvester"},
	}
}
