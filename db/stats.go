package db

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Returns play counts per hour since the given time. With a timezone (IANA name), hours are
// bucketed in that zone and keyed by their wall-clock time (in the UTC location), which is
// exact even for zones with half-hour offsets. Without one, keys are the instants each hour
// starts, for the caller to place in the server's local time.
func GetHourlyPlayCounts(userId int, since time.Time, timezone string) (map[time.Time]int, error) {
	var rows pgx.Rows
	var err error
	if timezone != "" {
		rows, err = Pool.Query(context.Background(),
			`SELECT date_trunc('hour', timestamp AT TIME ZONE $3) AS hour, COUNT(*)
			FROM history
			WHERE user_id = $1 AND timestamp >= $2
			GROUP BY 1`,
			userId, since, timezone)
	} else {
		rows, err = Pool.Query(context.Background(),
			`SELECT date_trunc('hour', timestamp) AS hour, COUNT(*)
			FROM history
			WHERE user_id = $1 AND timestamp >= $2
			GROUP BY 1`,
			userId, since)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	counts := make(map[time.Time]int)
	for rows.Next() {
		var hour time.Time
		var count int
		if err := rows.Scan(&hour, &count); err != nil {
			return nil, err
		}
		counts[hour] = count
	}
	return counts, rows.Err()
}

// A play as read back by ListenBrainz-compatible clients
type Listen struct {
	Timestamp time.Time
	Artist    string
	Title     string
	Album     string
}

// Up to count of a user's plays, newest first: the latest ones before maxTs if set, or else the
// earliest ones after minTs if set, or else the latest. Both bounds are exclusive and in whole
// seconds, as clients see listened_at, so paging from the last timestamp seen never repeats it.
func GetListens(userId, count int, minTs, maxTs *int64) ([]Listen, error) {
	query := `SELECT timestamp, artist, song_name, COALESCE(album_name, '') FROM history
		WHERE user_id = $1 AND timestamp < to_timestamp($2) ORDER BY timestamp DESC LIMIT $3`
	bound := int64(1) << 40 // no upper bound: tens of thousands of years from now
	switch {
	case maxTs != nil:
		bound = *maxTs
	case minTs != nil:
		// the earliest plays after minTs, which are then put newest first
		query = `SELECT * FROM (
			SELECT timestamp, artist, song_name, COALESCE(album_name, '') FROM history
			WHERE user_id = $1 AND timestamp >= to_timestamp($2) ORDER BY timestamp LIMIT $3
		) earliest ORDER BY timestamp DESC`
		bound = *minTs + 1
	}
	rows, err := Pool.Query(context.Background(), query, userId, bound, count)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var listens []Listen
	for rows.Next() {
		var l Listen
		if err := rows.Scan(&l.Timestamp, &l.Artist, &l.Title, &l.Album); err != nil {
			return nil, err
		}
		listens = append(listens, l)
	}
	return listens, rows.Err()
}

// How many plays a user has, and when their newest and oldest were (zero times if none)
func GetListenSummary(userId int) (count int, latest, oldest time.Time, err error) {
	var latestPg, oldestPg *time.Time
	err = Pool.QueryRow(context.Background(),
		"SELECT count(*), max(timestamp), min(timestamp) FROM history WHERE user_id = $1",
		userId).Scan(&count, &latestPg, &oldestPg)
	if latestPg != nil {
		latest, oldest = *latestPg, *oldestPg
	}
	return count, latest, oldest, err
}
