package db

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Rules that file plays under other artists than their source credits, like a leak an uploader
// put out under their own name: a song (by title) or an album (by title) of an artist is really by
// the artists to_artist lists, and for a song, on album to_album if that isn't "". Titles match in
// any case.
type PlayRules struct {
	songs  map[string]playRule // artist + "\x00" + lowercased title
	albums map[string]playRule // artist + "\x00" + lowercased album title
}

type playRule struct{ artist, album string }

func ruleKey(artist, title string) string {
	return artist + "\x00" + strings.ToLower(title)
}

func loadPlayRules(ctx context.Context, q querier, userId int) (PlayRules, error) {
	r := PlayRules{songs: map[string]playRule{}, albums: map[string]playRule{}}
	rows, err := q.Query(ctx,
		"SELECT artist, album, title, to_artist, to_album FROM play_rules WHERE user_id = $1", userId)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var artist, album, title string
		var to playRule
		if err := rows.Scan(&artist, &album, &title, &to.artist, &to.album); err != nil {
			return r, err
		}
		if title != "" {
			r.songs[ruleKey(artist, title)] = to
		} else {
			r.albums[ruleKey(artist, album)] = to
		}
	}
	return r, rows.Err()
}

// For a play whose first artist is artist: the artists it's really by (as text) and its album
func (r PlayRules) apply(artist, title, album string) (string, string, bool) {
	if to, ok := r.songs[ruleKey(artist, title)]; ok {
		if to.album != "" {
			album = to.album
		}
		return to.artist, album, true
	}
	if album != "" {
		if to, ok := r.albums[ruleKey(artist, album)]; ok {
			return to.artist, album, true
		}
	}
	return "", "", false
}

// Everything that decides how a user's scrobbles are saved
type Names struct {
	Artists ArtistNames
	Albums  AlbumNames
	Songs   SongNames
	Rules   PlayRules
}

func LoadNames(userId int) (Names, error) {
	var n Names
	var err error
	ctx := context.Background()
	if n.Artists, err = loadArtistNames(ctx, Pool, userId); err != nil {
		return n, err
	}
	if n.Albums, err = loadAlbumNames(ctx, Pool, userId); err != nil {
		return n, err
	}
	if n.Songs, err = LoadSongNames(userId); err != nil {
		return n, err
	}
	n.Rules, err = loadPlayRules(ctx, Pool, userId)
	return n, err
}

// How a play is saved, from what a source sent: its artist text, title and album, and the
// artists it credits. single is for sources that name one artist, like Spotify. The album still
// needs Albums.Canonical once the first artist's id is known.
func (n Names) Play(artist, title, album string, single bool) (string, string, string, []string) {
	var text string
	var artists []string
	if single {
		text, artists = n.Artists.Single(artist)
	} else {
		text = n.Artists.Canonical(artist)
		artists = n.Artists.Split(text)
	}
	title = n.Songs.For(artists, title)
	if len(artists) > 0 {
		if to, toAlbum, ok := n.Rules.apply(artists[0], title, album); ok {
			text, album, single = n.Artists.Canonical(to), toAlbum, false
			artists = n.Artists.Split(text)
			title = n.Songs.For(artists, title)
		}
	}
	if single {
		return text, title, album, n.Artists.SingleCredits(artist, title)
	}
	return text, title, album, n.Artists.Credits(text, title)
}

var ErrNoArtists = errors.New("name at least one artist")

// Files one of a user's songs, and their other songs by its artist with the same title in any
// case, under the artists artists lists (as scrobbles do) and, unless album is "", on that album.
// Their plays are rewritten to match, handling plays that become duplicates as dup says (see
// MergeArtists), and songs already there take them over. Scrobbles of the title by the artist are
// saved this way from now on. Returns how many plays were (or would be) removed as duplicates.
func MoveSong(userId, songId int, artists, album string, dup DuplicatePlays) (int, error) {
	ctx := context.Background()
	tx, err := Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	var title, artist string
	var artistId int
	err = tx.QueryRow(ctx,
		`SELECT s.title, a.name, a.id FROM songs s JOIN artists a ON a.id = s.artist_id
		WHERE s.user_id = $1 AND s.id = $2`,
		userId, songId).Scan(&title, &artist, &artistId)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrSongNotFound
	}
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO play_rules (user_id, artist, album, title, to_artist, to_album) VALUES ($1, $2, '', lower($3), $4, $5)
		ON CONFLICT (user_id, artist, album, title) DO UPDATE SET to_artist = EXCLUDED.to_artist, to_album = EXCLUDED.to_album`,
		userId, artist, title, artists, album)
	if err != nil {
		return 0, fmt.Errorf("saving the rule: %w", err)
	}
	removed, err := movePlays(ctx, tx, userId, artistId, artists, album,
		"artist_id = $2 AND lower(song_name) = lower($3)", artistId, title)
	if err != nil || (removed > 0 && dup == AbortOnDuplicates) {
		if err == nil {
			err = ErrDuplicatePlays
		}
		return removed, err
	}
	if err := finish(ctx, tx, dup); err != nil || dup == CountDuplicates {
		return removed, err
	}
	return removed, BackfillEntities()
}

// Files one of a user's albums, with its songs and plays, under the artists artists lists (as
// scrobbles do), like MoveSong does a song. Scrobbles of the album by its artist are saved this
// way from now on.
func MoveAlbum(userId, albumId int, artists string, dup DuplicatePlays) (int, error) {
	ctx := context.Background()
	tx, err := Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	var title, artist string
	var artistId int
	err = tx.QueryRow(ctx,
		`SELECT al.title, a.name, a.id FROM albums al JOIN artists a ON a.id = al.artist_id
		WHERE al.user_id = $1 AND al.id = $2`,
		userId, albumId).Scan(&title, &artist, &artistId)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrAlbumNotFound
	}
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO play_rules (user_id, artist, album, title, to_artist, to_album) VALUES ($1, $2, lower($3), '', $4, '')
		ON CONFLICT (user_id, artist, album, title) DO UPDATE SET to_artist = EXCLUDED.to_artist`,
		userId, artist, title, artists)
	if err != nil {
		return 0, fmt.Errorf("saving the rule: %w", err)
	}
	removed, err := movePlays(ctx, tx, userId, artistId, artists, "",
		"artist_id = $2 AND (lower(album_name) = lower($3) OR song_id IN (SELECT id FROM songs WHERE album_id = $4))",
		artistId, title, albumId)
	if err != nil || (removed > 0 && dup == AbortOnDuplicates) {
		if err == nil {
			err = ErrDuplicatePlays
		}
		return removed, err
	}
	if err := finish(ctx, tx, dup); err != nil || dup == CountDuplicates {
		return removed, err
	}
	return removed, BackfillEntities()
}

// Credits the plays where (with args from $2) to the artists text lists, on album if it isn't "",
// removing plays that become duplicates, then files their songs to match: under the first artist,
// on the same-titled album of theirs (or album), joining songs already there. An album whose songs
// all move goes along whole, keeping its cover. Leftovers of fromArtist that nothing uses are
// deleted. Returns how many plays were removed as duplicates.
func movePlays(ctx context.Context, tx pgx.Tx, userId, fromArtist int, text, album, where string,
	args ...any) (int, error) {
	names, err := loadArtistNames(ctx, tx, userId)
	if err != nil {
		return 0, err
	}
	text = names.Canonical(text)
	if len(names.Split(text)) == 0 {
		return 0, ErrNoArtists
	}

	rows, err := tx.Query(ctx, "SELECT id FROM history WHERE user_id = $1 AND ("+where+")",
		append([]any{userId}, args...)...)
	if err != nil {
		return 0, err
	}
	plays, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return 0, err
	}
	texts := make([]string, len(plays))
	for i := range texts {
		texts[i] = text
	}
	removed, err := rewritePlays(ctx, tx, userId, "artist", plays, texts)
	if err != nil {
		return 0, fmt.Errorf("renaming plays: %w", err)
	}
	if album != "" {
		_, err = tx.Exec(ctx, "UPDATE history SET album_name = $2 WHERE id = ANY($1)", plays, album)
		if err != nil {
			return 0, err
		}
	}
	if _, _, err := recreditPlays(ctx, tx, userId, names, "id = ANY($2)", plays); err != nil {
		return 0, err
	}

	// the songs those plays are filed under, which follow them
	var primary int
	if primary, _, err = getOrCreateArtist(ctx, tx, userId, names.Split(text)[0]); err != nil {
		return 0, err
	}
	rows, err = tx.Query(ctx,
		`SELECT s.id, COALESCE(s.album_id, 0), COALESCE(al.title, ''),
			NOT EXISTS (SELECT 1 FROM songs o WHERE o.album_id = s.album_id
				AND o.id NOT IN (SELECT song_id FROM history WHERE id = ANY($2) AND song_id IS NOT NULL))
		FROM songs s LEFT JOIN albums al ON al.id = s.album_id
		WHERE s.user_id = $1 AND s.id IN (SELECT song_id FROM history WHERE id = ANY($2))`,
		userId, plays)
	if err != nil {
		return 0, err
	}
	type song struct {
		id, album        int
		albumTitle       string
		wholeAlbumMoving bool
	}
	var songs []song
	for rows.Next() {
		var s song
		if err := rows.Scan(&s.id, &s.album, &s.albumTitle, &s.wholeAlbumMoving); err != nil {
			rows.Close()
			return 0, err
		}
		songs = append(songs, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	targets := map[int]int{} // old album -> album its songs go to
	var songIds, albumIds []int
	for _, s := range songs {
		target := 0
		switch {
		case album != "":
			if target, err = getOrCreateAlbumTx(ctx, tx, userId, album, primary); err != nil {
				return 0, err
			}
		case s.album != 0:
			var ok bool
			if target, ok = targets[s.album]; !ok {
				if target, err = albumFor(ctx, tx, userId, s.album, s.albumTitle, primary, s.wholeAlbumMoving); err != nil {
					return 0, err
				}
				targets[s.album] = target
			}
		}
		songIds, albumIds = append(songIds, s.id), append(albumIds, target)
	}
	if err := refileSongs(ctx, tx, userId, primary, songIds, albumIds); err != nil {
		return 0, err
	}
	return removed, relinkAndPrune(ctx, tx, userId, nil, []int{fromArtist})
}

// The album of artistId that songs of oldAlbum move to: oldAlbum itself if they all move and the
// artist has no album by its title yet, otherwise theirs, which takes any cover it lacks
func albumFor(ctx context.Context, tx pgx.Tx, userId, oldAlbum int, title string, artistId int,
	wholeAlbum bool) (int, error) {
	var existing int
	err := tx.QueryRow(ctx, "SELECT id FROM albums WHERE user_id = $1 AND title = $2 AND artist_id = $3",
		userId, title, artistId).Scan(&existing)
	if errors.Is(err, pgx.ErrNoRows) && wholeAlbum {
		for _, sql := range []string{
			"UPDATE albums SET artist_id = $2 WHERE id = $1",
			// its former titles are kept by the artist it's by
			`DELETE FROM album_aliases a WHERE a.album_id = $1 AND EXISTS (
				SELECT 1 FROM album_aliases b WHERE b.user_id = a.user_id AND b.artist_id = $2 AND b.name = a.name)`,
			"UPDATE album_aliases SET artist_id = $2 WHERE album_id = $1",
		} {
			if _, err := tx.Exec(ctx, sql, oldAlbum, artistId); err != nil {
				return 0, err
			}
		}
		return oldAlbum, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	target, err := getOrCreateAlbumTx(ctx, tx, userId, title, artistId)
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx,
		`UPDATE albums t SET
			cover_url = COALESCE(t.cover_url, f.cover_url),
			cover_source = CASE WHEN t.cover_url IS NULL THEN f.cover_source ELSE t.cover_source END,
			spotify_id = COALESCE(NULLIF(t.spotify_id, ''), f.spotify_id)
		FROM albums f WHERE t.id = $1 AND f.id = $2`,
		target, oldAlbum)
	return target, err
}

// Files songs under artistId on albums (0 for none), each joining a song of the same title already
// there, which takes its plays and any image or IDs it lacks
func refileSongs(ctx context.Context, tx pgx.Tx, userId, artistId int, songs, albums []int) error {
	if len(songs) == 0 {
		return nil
	}
	steps := []struct {
		what, sql string
		args      []any
	}{
		{"mapping songs", `CREATE TEMP TABLE song_moves ON COMMIT DROP AS
			WITH moves AS (
				SELECT * FROM unnest($2::int[], $3::int[]) AS m(id, album_id)
			), keyed AS (
				SELECT s.id, s.title,
					CASE WHEN m.id IS NULL THEN s.artist_id ELSE $4 END AS artist_id,
					CASE WHEN m.id IS NULL THEN s.album_id ELSE NULLIF(m.album_id, 0) END AS album_id,
					m.id IS NULL AS stays
				FROM songs s LEFT JOIN moves m ON m.id = s.id
				WHERE s.user_id = $1 AND (m.id IS NOT NULL OR (s.artist_id = $4 AND s.title IN (
					SELECT title FROM songs WHERE id IN (SELECT id FROM moves))))
			)
			SELECT id, artist_id, album_id, first_value(id) OVER (
				PARTITION BY title, artist_id, album_id ORDER BY stays DESC, id) AS keep
			FROM keyed`, []any{userId, songs, albums, artistId}},
		{"relinking plays", `UPDATE history h SET song_id = m.keep FROM song_moves m
			WHERE h.user_id = $1 AND h.song_id = m.id AND m.id <> m.keep`, []any{userId}},
		{"filling in kept songs", `UPDATE songs t SET
				image_url = COALESCE(t.image_url, f.image_url),
				image_source = CASE WHEN t.image_url IS NULL THEN f.image_source ELSE t.image_source END,
				duration_ms = COALESCE(t.duration_ms, f.duration_ms),
				spotify_id = COALESCE(NULLIF(t.spotify_id, ''), f.spotify_id),
				musicbrainz_id = COALESCE(NULLIF(t.musicbrainz_id, ''), f.musicbrainz_id)
			FROM song_moves m JOIN songs f ON f.id = m.id
			WHERE t.id = m.keep AND m.id <> m.keep AND t.user_id = $1`, []any{userId}},
		{"deleting folded songs", `DELETE FROM songs WHERE user_id = $1
			AND id IN (SELECT id FROM song_moves WHERE id <> keep)`, []any{userId}},
		{"moving songs", `UPDATE songs s SET artist_id = m.artist_id, album_id = m.album_id FROM song_moves m
			WHERE s.user_id = $1 AND s.id = m.id AND m.id = m.keep
				AND (s.artist_id IS DISTINCT FROM m.artist_id OR s.album_id IS DISTINCT FROM m.album_id)`, []any{userId}},
		{"cleaning up", `DROP TABLE song_moves`, nil},
	}
	for _, s := range steps {
		if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
			return fmt.Errorf("%s: %w", s.what, err)
		}
	}
	return nil
}

// GetOrCreateAlbum inside a transaction
func getOrCreateAlbumTx(ctx context.Context, tx pgx.Tx, userId int, title string, artistId int) (int, error) {
	var id int
	err := tx.QueryRow(ctx,
		`SELECT id FROM albums WHERE user_id = $1 AND artist_id = $3 AND (title = $2 OR id = (
			SELECT album_id FROM album_aliases WHERE user_id = $1 AND artist_id = $3 AND name = $2))
		ORDER BY title = $2 DESC LIMIT 1`,
		userId, title, artistId).Scan(&id)
	if err == nil || !errors.Is(err, pgx.ErrNoRows) {
		return id, err
	}
	err = tx.QueryRow(ctx,
		`INSERT INTO albums (user_id, title, artist_id) VALUES ($1, $2, $3)
		ON CONFLICT (user_id, title, artist_id) DO UPDATE SET title = EXCLUDED.title
		RETURNING id`,
		userId, title, artistId).Scan(&id)
	return id, err
}

// What a song's edit form starts with: the artists its latest play credits, and its album
func SongCredits(userId, songId int) (artists, album string, err error) {
	err = Pool.QueryRow(context.Background(),
		`SELECT COALESCE((SELECT array_to_string(ARRAY(
				SELECT a.name FROM unnest(h.artist_ids) WITH ORDINALITY u(id, i) JOIN artists a ON a.id = u.id
				ORDER BY i), ', ')
			FROM history h WHERE h.user_id = $1 AND h.song_id = $2 ORDER BY h.timestamp DESC LIMIT 1), a.name),
			COALESCE(al.title, '')
		FROM songs s JOIN artists a ON a.id = s.artist_id LEFT JOIN albums al ON al.id = s.album_id
		WHERE s.user_id = $1 AND s.id = $2`,
		userId, songId).Scan(&artists, &album)
	return artists, album, err
}
