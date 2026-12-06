package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	ErrAlbumNotFound   = errors.New("album not found")
	ErrAlbumTitleTaken = errors.New("the artist already has an album with that title")
)

// A user's former album titles (renamed or merged away), by artist id -> former title -> the
// album's current title
type AlbumNames map[int]map[string]string

func LoadAlbumNames(userId int) (AlbumNames, error) {
	return loadAlbumNames(context.Background(), Pool, userId)
}

func loadAlbumNames(ctx context.Context, q querier, userId int) (AlbumNames, error) {
	rows, err := q.Query(ctx,
		`SELECT aa.artist_id, aa.name, al.title FROM album_aliases aa JOIN albums al ON al.id = aa.album_id
		WHERE aa.user_id = $1`,
		userId)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := AlbumNames{}
	for rows.Next() {
		var artistId int
		var alias, title string
		if err := rows.Scan(&artistId, &alias, &title); err != nil {
			return nil, err
		}
		if names[artistId] == nil {
			names[artistId] = map[string]string{}
		}
		names[artistId][alias] = title
	}
	return names, rows.Err()
}

// The current title of the artist's album once called title, or title itself
func (a AlbumNames) Canonical(artistId int, title string) string {
	if current, ok := a[artistId][title]; ok {
		return current
	}
	return title
}

// Renames one of a user's albums, and plays of its songs. Scrobbles still using the old title
// are filed under it from now on.
func RenameAlbum(userId, albumId int, title string) error {
	ctx := context.Background()
	tx, err := Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var oldTitle string
	var artistId int
	err = tx.QueryRow(ctx,
		"SELECT title, COALESCE(artist_id, 0) FROM albums WHERE user_id = $1 AND id = $2 FOR UPDATE",
		userId, albumId).Scan(&oldTitle, &artistId)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAlbumNotFound
	}
	if err != nil {
		return err
	}
	if oldTitle == title {
		return nil
	}
	if err := renameAlbumTx(ctx, tx, userId, albumId, artistId, []string{oldTitle}, title); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Moves one of an artist's albums' songs to another of their albums, folding songs both have,
// deletes the first and names the one kept. The kept album takes over any cover or IDs it lacks,
// and both old titles are kept as aliases.
func MergeAlbums(userId, fromAlbumId, toAlbumId int, title string) error {
	ctx := context.Background()
	if fromAlbumId == toAlbumId {
		return errors.New("cannot merge an album into itself")
	}
	tx, err := Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx,
		`SELECT title, COALESCE(artist_id, 0) FROM albums WHERE user_id = $1 AND id IN ($2, $3)
		ORDER BY id = $2 DESC FOR UPDATE`,
		userId, fromAlbumId, toAlbumId)
	if err != nil {
		return err
	}
	var titles []string
	var artists []int
	for rows.Next() {
		var t string
		var a int
		if err := rows.Scan(&t, &a); err != nil {
			rows.Close()
			return err
		}
		titles, artists = append(titles, t), append(artists, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(titles) != 2 {
		return ErrAlbumNotFound
	}
	if artists[0] != artists[1] {
		return errors.New("the albums are by different artists")
	}

	all := []any{userId, fromAlbumId, toAlbumId}
	user := []any{userId}
	steps := []struct {
		what, sql string
		args      []any
	}{
		// songs both albums have, by title and artist
		{"mapping songs", `CREATE TEMP TABLE merge_album_songs ON COMMIT DROP AS
			SELECT f.id AS from_song, t.id AS to_song FROM songs f
			JOIN songs t ON t.user_id = f.user_id AND t.title = f.title
				AND t.artist_id IS NOT DISTINCT FROM f.artist_id AND t.album_id = $3
			WHERE f.user_id = $1 AND f.album_id = $2`, all},
		{"relinking plays", `UPDATE history h SET song_id = m.to_song FROM merge_album_songs m
			WHERE h.user_id = $1 AND h.song_id = m.from_song`, user},
		{"filling in shared songs", `UPDATE songs t SET
				image_url = COALESCE(t.image_url, f.image_url),
				image_source = CASE WHEN t.image_url IS NULL THEN f.image_source ELSE t.image_source END,
				duration_ms = COALESCE(t.duration_ms, f.duration_ms),
				spotify_id = COALESCE(NULLIF(t.spotify_id, ''), f.spotify_id),
				musicbrainz_id = COALESCE(NULLIF(t.musicbrainz_id, ''), f.musicbrainz_id)
			FROM merge_album_songs m JOIN songs f ON f.id = m.from_song
			WHERE t.id = m.to_song AND t.user_id = $1`, user},
		{"deleting shared songs", `DELETE FROM songs WHERE user_id = $1 AND id IN (SELECT from_song FROM merge_album_songs)`, user},
		{"moving songs", `UPDATE songs SET album_id = $3 WHERE user_id = $1 AND album_id = $2`, all},
		{"filling in the kept album", `UPDATE albums t SET
				cover_url = COALESCE(t.cover_url, f.cover_url),
				cover_source = CASE WHEN t.cover_url IS NULL THEN f.cover_source ELSE t.cover_source END,
				cover_fetched_at = CASE WHEN t.cover_url IS NULL THEN f.cover_fetched_at ELSE t.cover_fetched_at END,
				spotify_id = COALESCE(NULLIF(t.spotify_id, ''), f.spotify_id),
				musicbrainz_id = COALESCE(NULLIF(t.musicbrainz_id, ''), f.musicbrainz_id)
			FROM albums f WHERE t.user_id = $1 AND t.id = $3 AND f.id = $2`, all},
		{"moving aliases", `UPDATE album_aliases SET album_id = $3 WHERE user_id = $1 AND album_id = $2`, all},
		{"deleting the merged album", `DELETE FROM albums WHERE user_id = $1 AND id = $2`, all[:2]},
		{"cleaning up", `DROP TABLE merge_album_songs`, nil},
	}
	for _, s := range steps {
		if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
			return fmt.Errorf("%s: %w", s.what, err)
		}
	}
	if err := renameAlbumTx(ctx, tx, userId, toAlbumId, artists[0], titles, title); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Gives an album its new title, keeps the old ones as aliases and renames plays of its songs
func renameAlbumTx(ctx context.Context, tx pgx.Tx, userId, albumId, artistId int, oldTitles []string,
	title string) error {
	_, err := tx.Exec(ctx, "UPDATE albums SET title = $1 WHERE id = $2", title, albumId)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrAlbumTitleTaken
	}
	if err != nil {
		return fmt.Errorf("renaming the album: %w", err)
	}
	_, err = tx.Exec(ctx, "DELETE FROM album_aliases WHERE user_id = $1 AND artist_id = $2 AND name = $3",
		userId, artistId, title)
	if err != nil {
		return fmt.Errorf("clearing the new title's alias: %w", err)
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO album_aliases (user_id, artist_id, name, album_id)
		SELECT $1, $2, n, $3 FROM unnest($4::text[]) n WHERE n <> $5
		ON CONFLICT (user_id, artist_id, name) DO UPDATE SET album_id = EXCLUDED.album_id`,
		userId, artistId, albumId, oldTitles, title)
	if err != nil {
		return fmt.Errorf("saving aliases: %w", err)
	}
	_, err = tx.Exec(ctx,
		`UPDATE history h SET album_name = $3 FROM songs s
		WHERE h.user_id = $1 AND h.song_id = s.id AND s.album_id = $2 AND h.album_name IS DISTINCT FROM $3`,
		userId, albumId, title)
	if err != nil {
		return fmt.Errorf("renaming plays: %w", err)
	}
	return nil
}
