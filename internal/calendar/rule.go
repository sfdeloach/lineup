// Package calendar works out which communion services fall on which
// dates: the default rule (CAL-1, CAL-2), Ligonier Sunday (CAL-4) and
// the administrator's single-date changes (CAL-3), which are kept apart
// from the rule so they survive working it out again.
//
// An occasion is one communion date: a morning occasion has one or two
// services (the 1st and 2nd service), an evening occasion one. Each rule
// occasion has a key that names it independently of its date, such as
// 2027-01-morning, so a change to it still applies when the rule's date
// for it moves (a Ligonier Sunday entered later, say).
package calendar

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
)

// Formats.
const (
	Morning = "morning"
	Evening = "evening"
)

// Kinds of occasion.
const (
	KindMorning = "morning" // 1st Sunday morning, both services
	KindEvening = "evening" // 3rd Sunday evening
	KindMaundy  = "maundy"  // Maundy Thursday, morning format, one service
	KindAdded   = "added"   // added by hand
)

// Sources: where an occasion's date comes from (CAL-9).
const (
	ByRule    = "rule"
	Changed   = "changed"
	Added     = "added"
	Cancelled = "cancelled"
)

// Defaults are the start times the rule gives each kind of occasion.
type Defaults struct {
	Morning []string // 1st and 2nd service, HH:MM
	Evening string
	Maundy  string
}

// Occasion is one communion date.
type Occasion struct {
	Key      string   // 2027-01-morning, 2027-01-evening, 2027-maundy or added-N
	Kind     string   // KindMorning, KindEvening, KindMaundy or KindAdded
	Date     string   // YYYY-MM-DD, as it now stands
	Format   string   // Morning or Evening
	Times    []string // one per service, HH:MM, Eastern
	Source   string   // ByRule, Changed, Added or Cancelled
	RuleDate string   // the rule's date; "" for an added occasion
	ChangeID int64    // the change or addition behind it; 0 by the rule
}

// Services is the number of services on the occasion.
func (o Occasion) Services() int { return len(o.Times) }

// Generated reports whether Lineup builds lineups for the occasion yet:
// morning-format ones only, until evening lineups are built (GEN-5).
func (o Occasion) Generated() bool { return o.Format == Morning && o.Source != Cancelled }

// Name is how the occasion is described, such as "Communion Sunday
// morning" or "Maundy Thursday".
func (o Occasion) Name() string {
	switch o.Kind {
	case KindMorning:
		return "Communion Sunday morning"
	case KindEvening:
		return "Communion Sunday evening"
	case KindMaundy:
		return "Maundy Thursday (morning format)"
	}
	if o.Format == Evening {
		return "Added evening service"
	}
	return "Added morning-format service"
}

// Easter is Easter Sunday in the given year (Gregorian calendar), by the
// anonymous Gregorian algorithm (Meeus, Jones, Butcher) (CAL-2).
func Easter(year int) time.Time {
	a := year % 19
	b, c := year/100, year%100
	d, e := b/4, b%4
	f := (b + 8) / 25
	g := (b - f + 1) / 3
	h := (19*a + b - d - g + 15) % 30
	i, k := c/4, c%4
	l := (32 + 2*e + 2*i - h - k) % 7
	m := (a + 11*h + 22*l) / 451
	month := (h + l - 7*m + 114) / 31
	day := (h+l-7*m+114)%31 + 1
	return time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
}

// MaundyThursday is the Thursday before Easter.
func MaundyThursday(year int) time.Time { return Easter(year).AddDate(0, 0, -3) }

// nthSunday is the nth Sunday of a month.
func nthSunday(year int, month time.Month, n int) time.Time {
	first := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
	offset := (7 - int(first.Weekday())) % 7
	return first.AddDate(0, 0, offset+7*(n-1))
}

// Rule is the default list of occasions for a year (CAL-1): each month's
// 1st Sunday morning (both services) and 3rd Sunday evening, and Maundy
// Thursday (morning format, one service). If ligonier (YYYY-MM-DD, or
// "") is a month's 1st Sunday, that morning moves to the 2nd Sunday; the
// evening stays on the 3rd (CAL-4). Occasions are in date order.
func Rule(year int, ligonier string, d Defaults) []Occasion {
	var os []Occasion
	day := func(t time.Time) string { return t.Format(lineup.DateLayout) }
	for m := time.January; m <= time.December; m++ {
		morning := nthSunday(year, m, 1)
		if day(morning) == ligonier {
			morning = nthSunday(year, m, 2)
		}
		os = append(os,
			Occasion{Key: fmt.Sprintf("%04d-%02d-morning", year, m), Kind: KindMorning, Date: day(morning),
				Format: Morning, Times: append([]string(nil), d.Morning...)},
			Occasion{Key: fmt.Sprintf("%04d-%02d-evening", year, m), Kind: KindEvening, Date: day(nthSunday(year, m, 3)),
				Format: Evening, Times: []string{d.Evening}})
	}
	os = append(os, Occasion{Key: fmt.Sprintf("%04d-maundy", year), Kind: KindMaundy, Date: day(MaundyThursday(year)),
		Format: Morning, Times: []string{d.Maundy}})
	for i := range os {
		os[i].Source, os[i].RuleDate = ByRule, os[i].Date
	}
	sortOccasions(os)
	return os
}

func sortOccasions(os []Occasion) {
	sort.SliceStable(os, func(i, j int) bool {
		if os[i].Date != os[j].Date {
			return os[i].Date < os[j].Date
		}
		return first(os[i].Times) < first(os[j].Times)
	})
}

func first(ts []string) string {
	if len(ts) == 0 {
		return ""
	}
	return ts[0]
}

// KeyYear is the year a rule occasion's key belongs to, and whether the
// key names a rule occasion at all.
func KeyYear(key string) (int, bool) {
	if len(key) < 4 {
		return 0, false
	}
	y, err := strconv.Atoi(key[:4])
	if err != nil || y < 2000 || y > 2200 {
		return 0, false
	}
	rest := key[4:]
	switch {
	case rest == "-maundy":
		return y, true
	case len(rest) == len("-01-morning") || len(rest) == len("-01-evening"):
		m, err := strconv.Atoi(rest[1:3])
		if err != nil || m < 1 || m > 12 || rest[0] != '-' {
			return 0, false
		}
		return y, rest[3:] == "-morning" || rest[3:] == "-evening"
	}
	return 0, false
}

// AddedKey is the key of an occasion added by hand.
func AddedKey(id int64) string { return "added-" + strconv.FormatInt(id, 10) }

// AddedID is the addition behind an added occasion's key.
func AddedID(key string) (int64, bool) {
	s, ok := strings.CutPrefix(key, "added-")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(s, 10, 64)
	return id, err == nil && id > 0
}
