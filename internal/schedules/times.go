// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package schedules

import (
	"errors"
	"fmt"
	"math/bits"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Times is a schedule that was read: the minutes, hours and so on it names, a
// bit for each.
type Times struct {
	minutes, hours, days, months, weekdays uint64
	// anyDay and anyWeekday say that the field begins with "*". With both days
	// and weekdays named, cron runs when either fits.
	anyDay, anyWeekday bool
	atStart            bool // when the server starts
}

type unit struct {
	name     string
	min, max int
	names    []string // of min, min+1 and so on
}

var (
	minuteUnit  = unit{name: "minute", min: 0, max: 59}
	hourUnit    = unit{name: "hour", min: 0, max: 23}
	dayUnit     = unit{name: "day of the month", min: 1, max: 31}
	monthUnit   = unit{name: "month", min: 1, max: 12, names: []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}}
	weekdayUnit = unit{name: "weekday", min: 0, max: 7, names: []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat", "sun"}}
)

var shortcuts = map[string]string{
	"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *", "@weekly": "0 0 * * 0",
	"@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *",
}

// Parse reads a schedule as cron does.
func Parse(schedule string) (Times, error) {
	schedule = strings.ToLower(strings.TrimSpace(schedule))
	if schedule == "@reboot" {
		return Times{atStart: true}, nil
	}
	if long, ok := shortcuts[schedule]; ok {
		schedule = long
	}
	fields := strings.Fields(schedule)
	if len(fields) != 5 {
		return Times{}, errors.New("a schedule has five parts: minute, hour, day of the month, month and weekday")
	}
	t := Times{anyDay: fields[2][0] == '*', anyWeekday: fields[4][0] == '*'}
	for i, part := range []struct {
		unit
		to *uint64
	}{{minuteUnit, &t.minutes}, {hourUnit, &t.hours}, {dayUnit, &t.days}, {monthUnit, &t.months}, {weekdayUnit, &t.weekdays}} {
		var err error
		if *part.to, err = part.read(fields[i]); err != nil {
			return Times{}, err
		}
	}
	if t.weekdays&(1<<7) != 0 { // 7 is Sunday, too
		t.weekdays = t.weekdays&^(1<<7) | 1
	}
	return t, nil
}

func (u unit) read(field string) (uint64, error) {
	bad := func() (uint64, error) {
		return 0, fmt.Errorf("%q is not a %s: it is a number from %d to %d", field, u.name, u.min, u.max)
	}
	number := func(s string) (int, bool) {
		if i := slices.Index(u.names, s); i >= 0 {
			return u.min + i, true
		}
		n, err := strconv.Atoi(s)
		return n, err == nil && n >= u.min && n <= u.max
	}
	var set uint64
	for part := range strings.SplitSeq(field, ",") {
		span, stepText, stepped := strings.Cut(part, "/")
		step := 1
		if stepped {
			var err error
			if step, err = strconv.Atoi(stepText); err != nil || step < 1 {
				return bad()
			}
			step = min(step, u.max+1) // the next one is past the end either way
		}
		first, last := u.min, u.max
		if span != "*" {
			from, to, ranged := strings.Cut(span, "-")
			var ok bool
			if first, ok = number(from); !ok {
				return bad()
			}
			switch {
			case ranged:
				if last, ok = number(to); !ok {
					return bad()
				}
				if last == 0 && u.max == 7 { // friday to sunday
					last = 7
				}
				if last < first {
					return bad()
				}
			case !stepped:
				last = first
			}
		}
		for n := first; n <= last; n += step {
			set |= 1 << n
		}
	}
	return set, nil
}

func has(set uint64, n int) bool { return set&(1<<n) != 0 }

func (t Times) onDay(day time.Time) bool {
	inMonth, inWeek := has(t.days, day.Day()), has(t.weekdays, int(day.Weekday()))
	if t.anyDay || t.anyWeekday {
		return inMonth && inWeek
	}
	return inMonth || inWeek
}

// Next returns up to n times after a moment, in its time zone. A schedule that
// never comes (30 February) has none.
func (t Times) Next(after time.Time, n int) []time.Time {
	out := []time.Time{}
	if t.atStart {
		return out
	}
	location := after.Location()
	year, month, day := after.Date()
	for limit := year + 9; year <= limit && len(out) < n; {
		date := time.Date(year, month, day, 12, 0, 0, 0, time.UTC) // of the calendar only
		if year, month, day = date.Date(); !has(t.months, int(month)) {
			month, day = month+1, 1
			continue
		}
		if t.onDay(date) {
			for hour := range 24 {
				for minute := range 60 {
					if len(out) == n || !has(t.hours, hour) || !has(t.minutes, minute) {
						continue
					}
					// An hour that the change of the clocks leaves out is moved.
					at := time.Date(year, month, day, hour, minute, 0, 0, location)
					if at.After(after) && (len(out) == 0 || at.After(out[len(out)-1])) {
						out = append(out, at)
					}
				}
			}
		}
		day++
	}
	return out
}

// ---- in words ----

func numbers(set uint64) []int {
	var out []int
	for set != 0 {
		n := bits.TrailingZeros64(set)
		out = append(out, n)
		set &^= 1 << n
	}
	return out
}

// every returns the step of a set that repeats evenly over all of a unit, or 0.
func every(set uint64, size int) int {
	list := numbers(set)
	if len(list) < 2 || list[0] != 0 || size%len(list) != 0 {
		return 0
	}
	step := size / len(list)
	for i, n := range list {
		if n != i*step {
			return 0
		}
	}
	return step
}

// row reports whether numbers follow each other, at least three of them.
func row(list []int) bool { return len(list) > 2 && list[len(list)-1]-list[0] == len(list)-1 }

func listed(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

func plural(n int, one string) string {
	if n == 1 {
		return one
	}
	return strconv.Itoa(n) + " " + one + "s"
}

// Words says what a schedule means, or "" when that takes more than a short
// sentence.
func (t Times) Words() string {
	if t.atStart {
		return "When the server starts"
	}
	const allDays = "Every day"
	days := t.dayWords(allDays)
	if days == "" {
		return ""
	}
	minutes, hours := numbers(t.minutes), numbers(t.hours)
	clock := func(hour, minute int) string { return fmt.Sprintf("%02d:%02d", hour, minute) }
	again := "" // several times a day
	stepM, stepH := every(t.minutes, 60), every(t.hours, 24)
	switch {
	case stepM > 0 && len(hours) == 24:
		again = "Every " + plural(stepM, "minute")
	case stepM > 0 && len(hours) == 1:
		again = "Every " + plural(stepM, "minute") + " from " + clock(hours[0], 0) + " to " + clock(hours[0], 59)
	case stepM > 0 && row(hours):
		again = "Every " + plural(stepM, "minute") + " from " + clock(hours[0], 0) + " to " + clock(hours[len(hours)-1], 59)
	case len(minutes) != 1:
		return ""
	case stepH > 0:
		if again = "Every " + plural(stepH, "hour"); minutes[0] != 0 {
			again += ", at " + plural(minutes[0], "minute") + " past"
			again = strings.Replace(again, "at minute past", "at 1 minute past", 1)
		}
	case row(hours):
		again = "Every hour from " + clock(hours[0], minutes[0]) + " to " + clock(hours[len(hours)-1], minutes[0])
	case len(hours) <= 4:
		at := make([]string, len(hours))
		for i, hour := range hours {
			if at[i] = clock(hour, minutes[0]); at[i] == "00:00" {
				at[i] = "midnight"
			}
		}
		return days + " at " + listed(at)
	default:
		return ""
	}
	if days == allDays {
		return again
	}
	if !strings.HasPrefix(days, "Monday") && !strings.HasPrefix(days, "Saturday") {
		days = strings.ToLower(days[:1]) + days[1:]
	}
	return again + ", " + days
}

func (t Times) dayWords(allDays string) string {
	days, months, weekdays := numbers(t.days), numbers(t.months), numbers(t.weekdays)
	everyMonth, everyDay, everyWeekday := len(months) == 12, len(days) == 31, len(weekdays) == 7
	switch {
	case everyDay && everyWeekday && everyMonth:
		return allDays
	case everyDay && everyMonth && t.anyDay:
		switch {
		case slices.Equal(weekdays, []int{1, 2, 3, 4, 5}):
			return "Monday to Friday"
		case slices.Equal(weekdays, []int{0, 6}):
			return "Saturday and Sunday"
		}
		if weekdays[0] == 0 { // the week ends with it
			weekdays = append(weekdays[1:], 0)
		}
		names := make([]string, len(weekdays))
		for i, d := range weekdays {
			names[i] = time.Weekday(d).String()
		}
		return "Every " + listed(names)
	case everyWeekday && t.anyWeekday && len(days) <= 3 && everyMonth:
		names := make([]string, len(days))
		for i, d := range days {
			names[i] = ordinal(d)
		}
		return "On the " + listed(names) + " of every month"
	case everyWeekday && t.anyWeekday && len(days) == 1 && len(months) == 1:
		return "Every year on " + strconv.Itoa(days[0]) + " " + time.Month(months[0]).String()
	}
	return ""
}

func ordinal(n int) string {
	end := "th"
	if n < 11 || n > 13 {
		switch n % 10 {
		case 1:
			end = "st"
		case 2:
			end = "nd"
		case 3:
			end = "rd"
		}
	}
	return strconv.Itoa(n) + end
}
