package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	ErrSongNotFound   = errors.New("song not found")
	ErrSongTitleTaken = errors.New("the artist already has a song with that title on that album")
)

// A user's former song titles (renamed or merged away), by the artist's current name -> former
// title -> current title. By name, since plays are matched to it before their artists are looked up.
type SongNames map[string]map[string]string

func LoadSongNames(userId int) (SongNames, error) {
	rows, err := Pool.Query(context.Background(),
		`SELECT a.name, sa.name, sa.title FROM song_aliases sa JOIN artists a ON a.id = sa.artist_id
		WHERE sa.user_id = $1`,
		userId)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := SongNames{}
	for rows.Next() {
		var artist, alias, title string
		if err := rows.Scan(&artist, &alias, &title); err != nil {
			return nil, err
		}
		if names[artist] == nil {
			names[artist] = map[string]string{}
		}
		names[artist][alias] = title
	}
	return names, rows.Err()
}

// The current title of the artist's song once called title, or title itself
func (s SongNames) Canonical(artist, title string) string {
	if current, ok := s[artist][title]; ok {
		return current
	}
	return title
}

// The current title of a song by these artists (the first is the one its title is filed under)
func (s SongNames) For(artists []string, title string) string {
	if len(artists) == 0 {
		return title
	}
	return s.Canonical(artists[0], title)
}

// The song an artist has with this exact title on this album (0 for none)
func GetSongByKey(userId int, title string, artistId, albumId int) (Song, error) {
	var song Song
	err := Pool.QueryRow(context.Background(),
		`SELECT id FROM songs WHERE user_id = $1 AND title = $2 AND artist_id = $3
			AND album_id IS NOT DISTINCT FROM NULLIF($4, 0)`,
		userId, title, artistId, albumId).Scan(&song.Id)
	if err != nil {
		return song, err
	}
	return GetSongById(song.Id)
}

// Renames one of a user's songs, and its plays, handling plays that become duplicates as dup says
// (see MergeArtists). Scrobbles of the artist still using the old title are saved under the new
// one from now on. Returns how many plays were (or would be) removed as duplicates.
func RenameSong(userId, songId int, title string, dup DuplicatePlays) (int, error) {
	ctx := context.Background()
	tx, err := Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	var oldTitle string
	var artistId int
	err = tx.QueryRow(ctx,
		"SELECT title, COALESCE(artist_id, 0) FROM songs WHERE user_id = $1 AND id = $2 FOR UPDATE",
		userId, songId).Scan(&oldTitle, &artistId)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrSongNotFound
	}
	if err != nil {
		return 0, err
	}
	if oldTitle == title {
		return 0, nil
	}
	removed, err := renameSongTx(ctx, tx, userId, songId, artistId, []string{oldTitle}, title, dup)
	if err != nil {
		return removed, err
	}
	return removed, finish(ctx, tx, dup)
}

// Moves one of an artist's songs' plays to another of their songs (on any album), deletes the
// first and names the one kept, which takes over any image or IDs it lacks. Plays that become
// duplicates are handled as dup says (see MergeArtists). Returns how many plays were (or would be)
// removed as duplicates.
func MergeSongs(userId, fromSongId, toSongId int, title string, dup DuplicatePlays) (int, error) {
	ctx := context.Background()
	if fromSongId == toSongId {
		return 0, errors.New("cannot merge a song into itself")
	}
	tx, err := Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx,
		`SELECT title, COALESCE(artist_id, 0) FROM songs WHERE user_id = $1 AND id IN ($2, $3)
		ORDER BY id = $2 DESC FOR UPDATE`,
		userId, fromSongId, toSongId)
	if err != nil {
		return 0, err
	}
	var titles []string
	var artists []int
	for rows.Next() {
		var t string
		var a int
		if err := rows.Scan(&t, &a); err != nil {
			rows.Close()
			return 0, err
		}
		titles, artists = append(titles, t), append(artists, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(titles) != 2 {
		return 0, ErrSongNotFound
	}
	if artists[0] != artists[1] {
		return 0, errors.New("the songs are by different artists")
	}

	all := []any{userId, fromSongId, toSongId}
	steps := []struct {
		what, sql string
		args      []any
	}{
		{"moving plays", `UPDATE history SET song_id = $3 WHERE user_id = $1 AND song_id = $2`, all},
		{"filling in the kept song", `UPDATE songs t SET
				image_url = COALESCE(t.image_url, f.image_url),
				image_source = CASE WHEN t.image_url IS NULL THEN f.image_source ELSE t.image_source END,
				image_fetched_at = CASE WHEN t.image_url IS NULL THEN f.image_fetched_at ELSE t.image_fetched_at END,
				duration_ms = COALESCE(t.duration_ms, f.duration_ms),
				spotify_id = COALESCE(NULLIF(t.spotify_id, ''), f.spotify_id),
				musicbrainz_id = COALESCE(NULLIF(t.musicbrainz_id, ''), f.musicbrainz_id)
			FROM songs f WHERE t.user_id = $1 AND t.id = $3 AND f.id = $2`, all},
		{"deleting the merged song", `DELETE FROM songs WHERE user_id = $1 AND id = $2`, all[:2]},
	}
	for _, s := range steps {
		if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
			return 0, fmt.Errorf("%s: %w", s.what, err)
		}
	}
	removed, err := renameSongTx(ctx, tx, userId, toSongId, artists[0], titles, title, dup)
	if err != nil {
		return removed, err
	}
	return removed, finish(ctx, tx, dup)
}

// Gives a song its new title, keeps the old ones as aliases and renames its plays
func renameSongTx(ctx context.Context, tx pgx.Tx, userId, songId, artistId int, oldTitles []string,
	title string, dup DuplicatePlays) (int, error) {
	_, err := tx.Exec(ctx, "UPDATE songs SET title = $1 WHERE id = $2", title, songId)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return 0, ErrSongTitleTaken
	}
	if err != nil {
		return 0, fmt.Errorf("renaming the song: %w", err)
	}

	_, err = tx.Exec(ctx, "DELETE FROM song_aliases WHERE user_id = $1 AND artist_id = $2 AND name = $3",
		userId, artistId, title)
	if err == nil {
		// aliases that led to an old title lead to the new one
		_, err = tx.Exec(ctx,
			"UPDATE song_aliases SET title = $3 WHERE user_id = $1 AND artist_id = $2 AND title = ANY($4)",
			userId, artistId, title, oldTitles)
	}
	if err == nil {
		_, err = tx.Exec(ctx,
			`INSERT INTO song_aliases (user_id, artist_id, name, title)
			SELECT $1, $2, n, $3 FROM unnest($4::text[]) n WHERE n <> $3
			ON CONFLICT (user_id, artist_id, name) DO UPDATE SET title = EXCLUDED.title`,
			userId, artistId, title, oldTitles)
	}
	if err != nil {
		return 0, fmt.Errorf("saving aliases: %w", err)
	}

	rows, err := tx.Query(ctx,
		"SELECT id FROM history WHERE user_id = $1 AND song_id = $2 AND song_name IS DISTINCT FROM $3",
		userId, songId, title)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return 0, err
	}
	titles := make([]string, len(ids))
	for i := range titles {
		titles[i] = title
	}
	removed, err := rewritePlays(ctx, tx, userId, "song_name", ids, titles)
	if err != nil {
		return 0, fmt.Errorf("renaming plays: %w", err)
	}
	if removed > 0 && dup == AbortOnDuplicates {
		return removed, ErrDuplicatePlays
	}
	return removed, nil
}
