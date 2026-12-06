package web

import (
	"context"
	"testing"
	"time"

	"muzi/db"
	"muzi/internal/dbtest"
)

func TestRhythmViews(t *testing.T) {
	dbtest.Setup(t)
	user, _ := dbtest.CreateUser(t)
	loc := time.UTC
	today := startOfDay(time.Now().In(loc))
	play := func(at time.Time) {
		t.Helper()
		_, err := db.Pool.Exec(context.Background(),
			`INSERT INTO history (user_id, timestamp, song_name, artist, platform) VALUES ($1, $2, $3, 'A', 'test')`,
			user, at, at.String())
		if err != nil {
			t.Fatal(err)
		}
	}
	play(today.Add(time.Hour))                        // today, 1am
	play(today.AddDate(0, 0, -1).Add(14 * time.Hour)) // yesterday, 2pm
	play(today.AddDate(0, 0, -20))                    // in the month, not the week
	play(today.AddDate(0, 0, -200))                   // in the year only

	year := buildRhythm(user, loc, "", "nonsense")
	if year.View != "year" || year.Total != 4 || len(year.Weeks) != heatmapWeeks {
		t.Errorf("year view: %s, %d plays, %d weeks", year.View, year.Total, len(year.Weeks))
	}

	month := buildRhythm(user, loc, "", "month")
	if month.Total != 3 || len(month.Weeks) != calendarWeeks || month.ActiveDays != 3 {
		t.Errorf("month view: %d plays, %d weeks, %d active days; want 3, %d, 3",
			month.Total, len(month.Weeks), month.ActiveDays, calendarWeeks)
	}
	last := month.Weeks[calendarWeeks-1].Days
	if !last[today.Weekday()].Date.Equal(today) {
		t.Error("the month view's last week doesn't hold today")
	}

	week := buildRhythm(user, loc, "", "week")
	if week.Total != 2 || len(week.Days) != daysPerWeek || week.CurrentStreak != 2 || week.LongestStreak != 2 {
		t.Errorf("week view: %d plays, %d days, streaks %d/%d; want 2, 7, 2/2",
			week.Total, len(week.Days), week.CurrentStreak, week.LongestStreak)
	}
	todayRow := week.Days[daysPerWeek-1]
	if !todayRow.Date.Equal(today) || len(todayRow.Hours) != 24 || todayRow.Hours[1].Count != 1 {
		t.Errorf("the week view's last row is %v with %d hours, 1am has %d plays",
			todayRow.Date, len(todayRow.Hours), todayRow.Hours[1].Count)
	}
	if week.Days[daysPerWeek-2].Hours[14].Count != 1 {
		t.Error("yesterday's 2pm play isn't in its hour")
	}
}
