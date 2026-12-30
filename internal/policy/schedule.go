package policy

import (
	"time"

	"krushnet/internal/store"
)

// AllDays is the days bitmask for every day of the week (bit 0 = Sunday).
const AllDays = 0x7f

// ScheduleActive reports whether t (already in the configured timezone) falls inside sc.
//
// A window with EndMin > StartMin runs within one day. A window with EndMin < StartMin
// runs overnight: it starts on a selected day and ends the next morning, so the early
// morning part belongs to the previous day's selection. StartMin == EndMin means all day.
func ScheduleActive(sc store.Schedule, t time.Time) bool {
	m := t.Hour()*60 + t.Minute()
	day := int(t.Weekday())
	on := func(d int) bool { return sc.Days&(1<<uint((d+7)%7)) != 0 }
	switch {
	case sc.StartMin == sc.EndMin:
		return on(day)
	case sc.StartMin < sc.EndMin:
		return on(day) && m >= sc.StartMin && m < sc.EndMin
	default:
		return (on(day) && m >= sc.StartMin) || (on(day-1) && m < sc.EndMin)
	}
}

// ValidSchedule checks a schedule's fields.
func ValidSchedule(sc store.Schedule) bool {
	return sc.Name != "" && sc.Days > 0 && sc.Days <= AllDays &&
		sc.StartMin >= 0 && sc.StartMin < 1440 && sc.EndMin >= 0 && sc.EndMin < 1440
}
