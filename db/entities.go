package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgtype"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type Artist struct {
	Id            int
	UserId        int
	Name          string
	ImageUrl      string
	Bio           string
	SpotifyId     string
	MusicbrainzId string
}

type Album struct {
	Id            int
	UserId        int
	Title         string
	ArtistId      int
	CoverUrl      string
	SpotifyId     string
	MusicbrainzId string
}

type Song struct {
	Id            int
	UserId        int
	Title         string
	ArtistId      int
	AlbumId       int
	DurationMs    int
	SpotifyId     string
	MusicbrainzId string
	ImageUrl      string
}

func GetOrCreateArtist(userId int, name string) (int, bool, error) {
	id, created, err := getOrCreateArtist(context.Background(), Pool, userId, name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error creating artist: %v\n", err)
	}
	return id, created, err
}

func getOrCreateArtist(ctx context.Context, q querier, userId int, name string) (int, bool, error) {
	if name == "" {
		return 0, false, nil
	}

	var id int
	err := q.QueryRow(ctx, "SELECT id FROM artists WHERE user_id = $1 AND name = $2", userId, name).Scan(&id)
	if err == nil {
		return id, false, nil
	}

	// a name the user renamed or merged away belongs to the artist it became
	err = q.QueryRow(ctx, "SELECT artist_id FROM artist_aliases WHERE user_id = $1 AND name = $2",
		userId, name).Scan(&id)
	if err == nil {
		return id, false, nil
	}

	err = q.QueryRow(ctx,
		`INSERT INTO artists (user_id, name) VALUES ($1, $2)
		ON CONFLICT (user_id, name) DO UPDATE SET name = EXCLUDED.name
		RETURNING id`,
		userId, name).Scan(&id)
	if err != nil {
		return 0, false, err
	}
	return id, true, nil
}

func GetArtistById(id int) (Artist, error) {
	var artist Artist
	var imageUrlPg, bioPg, spotifyIdPg, musicbrainzIdPg pgtype.Text
	err := Pool.QueryRow(context.Background(),
		"SELECT id, user_id, name, image_url, bio, spotify_id, musicbrainz_id FROM artists WHERE id = $1",
		id).Scan(&artist.Id, &artist.UserId, &artist.Name, &imageUrlPg, &bioPg, &spotifyIdPg, &musicbrainzIdPg)
	if err != nil {
		return Artist{}, err
	}
	if imageUrlPg.Status == pgtype.Present {
		artist.ImageUrl = imageUrlPg.String
	}
	if bioPg.Status == pgtype.Present {
		artist.Bio = bioPg.String
	}
	if spotifyIdPg.Status == pgtype.Present {
		artist.SpotifyId = spotifyIdPg.String
	}
	if musicbrainzIdPg.Status == pgtype.Present {
		artist.MusicbrainzId = musicbrainzIdPg.String
	}
	return artist, nil
}

// Falls back to the artist a former name was renamed or merged into, so old links keep working
func GetArtistByName(userId int, name string) (Artist, error) {
	var artist Artist
	var imageUrlPg, bioPg, spotifyIdPg, musicbrainzIdPg pgtype.Text
	err := Pool.QueryRow(context.Background(),
		`SELECT id, user_id, name, image_url, bio, spotify_id, musicbrainz_id FROM artists
		WHERE user_id = $1 AND (name = $2 OR id = (
			SELECT artist_id FROM artist_aliases WHERE user_id = $1 AND name = $2))
		ORDER BY name = $2 DESC LIMIT 1`,
		userId, name).Scan(&artist.Id, &artist.UserId, &artist.Name, &imageUrlPg, &bioPg, &spotifyIdPg, &musicbrainzIdPg)
	if err != nil {
		return Artist{}, err
	}
	if imageUrlPg.Status == pgtype.Present {
		artist.ImageUrl = imageUrlPg.String
	}
	if bioPg.Status == pgtype.Present {
		artist.Bio = bioPg.String
	}
	if spotifyIdPg.Status == pgtype.Present {
		artist.SpotifyId = spotifyIdPg.String
	}
	if musicbrainzIdPg.Status == pgtype.Present {
		artist.MusicbrainzId = musicbrainzIdPg.String
	}
	return artist, nil
}

// A changed image_url is marked as a custom override; an empty one hands the image back to auto-fetching.
func UpdateArtist(id int, name, imageUrl, bio, spotifyId, musicbrainzId string) error {
	_, err := Pool.Exec(context.Background(),
		`UPDATE artists SET
			name = $1,
			image_source = CASE
				WHEN $2 = '' THEN NULL
				WHEN image_url IS DISTINCT FROM $2 THEN 'custom'
				ELSE image_source END,
			image_fetched_at = CASE WHEN $2 = '' THEN NULL ELSE image_fetched_at END,
			image_url = NULLIF($2, ''),
			bio = $3, spotify_id = $4, musicbrainz_id = $5
		WHERE id = $6`,
		name, imageUrl, bio, spotifyId, musicbrainzId, id)
	return err
}

func SearchArtists(userId int, query string) ([]Artist, float64, error) {
	likePattern := "%" + query + "%"
	rows, err := Pool.Query(context.Background(),
		`SELECT id, user_id, name, image_url, bio, spotify_id, musicbrainz_id, similarity(name, $2) as sim
		FROM artists WHERE user_id = $1 AND (similarity(name, $2) > 0.1 OR LOWER(name) LIKE LOWER($3))
		ORDER BY similarity(name, $2) DESC LIMIT 20`,
		userId, query, likePattern)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var artists []Artist
	var maxSim float64
	for rows.Next() {
		var a Artist
		var imageUrlPg, bioPg, spotifyIdPg, musicbrainzIdPg pgtype.Text
		var sim float64
		err := rows.Scan(&a.Id, &a.UserId, &a.Name, &imageUrlPg, &bioPg, &spotifyIdPg, &musicbrainzIdPg, &sim)
		if err != nil {
			return nil, 0, err
		}
		if imageUrlPg.Status == pgtype.Present {
			a.ImageUrl = imageUrlPg.String
		}
		if bioPg.Status == pgtype.Present {
			a.Bio = bioPg.String
		}
		if spotifyIdPg.Status == pgtype.Present {
			a.SpotifyId = spotifyIdPg.String
		}
		if musicbrainzIdPg.Status == pgtype.Present {
			a.MusicbrainzId = musicbrainzIdPg.String
		}
		artists = append(artists, a)
		if sim > maxSim {
			maxSim = sim
		}
	}
	return artists, maxSim, nil
}

func GetOrCreateAlbum(userId int, title string, artistId int) (int, bool, error) {
	if title == "" {
		return 0, false, nil
	}

	var id int
	err := Pool.QueryRow(context.Background(),
		"SELECT id FROM albums WHERE user_id = $1 AND title = $2 AND (artist_id = $3 OR (artist_id IS NULL AND $3 IS NULL))",
		userId, title, artistId).Scan(&id)
	if err == nil {
		return id, false, nil
	}

	// a title the user renamed or merged away belongs to the album it became
	err = Pool.QueryRow(context.Background(),
		"SELECT album_id FROM album_aliases WHERE user_id = $1 AND artist_id = $2 AND name = $3",
		userId, artistId, title).Scan(&id)
	if err == nil {
		return id, false, nil
	}

	err = Pool.QueryRow(context.Background(),
		`INSERT INTO albums (user_id, title, artist_id) VALUES ($1, $2, $3) 
		ON CONFLICT (user_id, title, artist_id) DO UPDATE SET title = EXCLUDED.title
		RETURNING id`,
		userId, title, artistId).Scan(&id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error creating album: %v\n", err)
		return 0, false, err
	}
	return id, true, nil
}

func GetAlbumById(id int) (Album, error) {
	var album Album
	err := Pool.QueryRow(context.Background(),
		`SELECT id, user_id, title, COALESCE(artist_id, 0), COALESCE(cover_url, ''),
			COALESCE(spotify_id, ''), COALESCE(musicbrainz_id, '')
		FROM albums WHERE id = $1`,
		id).Scan(&album.Id, &album.UserId, &album.Title, &album.ArtistId, &album.CoverUrl,
		&album.SpotifyId, &album.MusicbrainzId)
	if err != nil {
		return Album{}, err
	}
	return album, nil
}

func GetAlbumByName(userId int, title string, artistId int) (Album, error) {
	var album Album
	var artistIdVal int
	var coverUrlPg, spotifyIdPg, musicbrainzIdPg pgtype.Text

	var query string
	var args []interface{}
	// falling back to the album a former title was renamed or merged into, so old links work
	if artistId > 0 {
		query = `SELECT id, user_id, title, artist_id, cover_url, spotify_id, musicbrainz_id
			FROM albums WHERE user_id = $1 AND artist_id = $3 AND (title = $2 OR id = (
				SELECT album_id FROM album_aliases WHERE user_id = $1 AND artist_id = $3 AND name = $2))
			ORDER BY title = $2 DESC LIMIT 1`
		args = []interface{}{userId, title, artistId}
	} else {
		query = `SELECT id, user_id, title, artist_id, cover_url, spotify_id, musicbrainz_id
			FROM albums WHERE user_id = $1 AND (title = $2 OR id IN (
				SELECT album_id FROM album_aliases WHERE user_id = $1 AND name = $2))
			ORDER BY title = $2 DESC LIMIT 1`
		args = []interface{}{userId, title}
	}

	err := Pool.QueryRow(context.Background(), query, args...).Scan(
		&album.Id, &album.UserId, &album.Title, &artistIdVal, &coverUrlPg,
		&spotifyIdPg, &musicbrainzIdPg)
	if err != nil {
		return Album{}, err
	}
	album.ArtistId = artistIdVal
	if coverUrlPg.Status == pgtype.Present {
		album.CoverUrl = coverUrlPg.String
	}
	if spotifyIdPg.Status == pgtype.Present {
		album.SpotifyId = spotifyIdPg.String
	}
	if musicbrainzIdPg.Status == pgtype.Present {
		album.MusicbrainzId = musicbrainzIdPg.String
	}
	return album, nil
}

func UpdateAlbum(id int, title, coverUrl, spotifyId, musicbrainzId string) error {
	_, err := Pool.Exec(context.Background(),
		`UPDATE albums SET 
			title = COALESCE(NULLIF($1, ''), title),
			cover_source = CASE
				WHEN $2 <> '' AND cover_url IS DISTINCT FROM $2 THEN 'custom'
				ELSE cover_source END,
			cover_url = COALESCE(NULLIF($2, ''), cover_url),
			spotify_id = COALESCE(NULLIF($3, ''), spotify_id),
			musicbrainz_id = COALESCE(NULLIF($4, ''), musicbrainz_id)
		WHERE id = $5`,
		title, coverUrl, spotifyId, musicbrainzId, id)
	return err
}

func UpdateAlbumField(id int, field string, value string) error {
	var query string
	switch field {
	case "title":
		query = "UPDATE albums SET title = $1 WHERE id = $2"
	case "cover_url":
		// empty value resets the cover to auto-fetching
		query = `UPDATE albums SET
			cover_source = CASE WHEN $1 = '' THEN NULL ELSE 'custom' END,
			cover_fetched_at = NULL,
			cover_url = NULLIF($1, '')
		WHERE id = $2`
	case "spotify_id":
		query = "UPDATE albums SET spotify_id = $1 WHERE id = $2"
	case "musicbrainz_id":
		query = "UPDATE albums SET musicbrainz_id = $1 WHERE id = $2"
	default:
		return fmt.Errorf("unknown field: %s", field)
	}
	_, err := Pool.Exec(context.Background(), query, value, id)
	return err
}

func SearchAlbums(userId int, query string) ([]Album, float64, error) {
	likePattern := "%" + query + "%"
	rows, err := Pool.Query(context.Background(),
		`SELECT id, user_id, title, artist_id, cover_url, spotify_id, musicbrainz_id, similarity(title, $2) as sim
		FROM albums WHERE user_id = $1 AND (similarity(title, $2) > 0.1 OR LOWER(title) LIKE LOWER($3))
		ORDER BY similarity(title, $2) DESC LIMIT 20`,
		userId, query, likePattern)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var albums []Album
	var maxSim float64
	for rows.Next() {
		var a Album
		var artistIdVal int
		var coverUrlPg, spotifyIdPg, musicbrainzIdPg pgtype.Text
		var sim float64
		err := rows.Scan(&a.Id, &a.UserId, &a.Title, &artistIdVal, &coverUrlPg, &spotifyIdPg, &musicbrainzIdPg, &sim)
		if err != nil {
			return nil, 0, err
		}
		a.ArtistId = artistIdVal
		if coverUrlPg.Status == pgtype.Present {
			a.CoverUrl = coverUrlPg.String
		}
		if spotifyIdPg.Status == pgtype.Present {
			a.SpotifyId = spotifyIdPg.String
		}
		if musicbrainzIdPg.Status == pgtype.Present {
			a.MusicbrainzId = musicbrainzIdPg.String
		}
		albums = append(albums, a)
		if sim > maxSim {
			maxSim = sim
		}
	}
	return albums, maxSim, nil
}

// Creates album and song rows for history entries that don't have them yet (imports only
// create artists) and links each entry to its song
func BackfillEntities() error {
	tx, err := Pool.Begin(context.Background())
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())

	_, err = tx.Exec(context.Background(),
		`INSERT INTO albums (user_id, title, artist_id)
		SELECT DISTINCT user_id, album_name, artist_id FROM history
		WHERE song_id IS NULL AND artist_id IS NOT NULL AND album_name IS NOT NULL AND album_name <> ''
		ON CONFLICT (user_id, title, artist_id) DO NOTHING`)
	if err != nil {
		return fmt.Errorf("creating albums: %w", err)
	}

	_, err = tx.Exec(context.Background(),
		`INSERT INTO songs (user_id, title, artist_id, album_id)
		SELECT DISTINCT h.user_id, h.song_name, h.artist_id, al.id
		FROM history h
		LEFT JOIN albums al ON al.user_id = h.user_id AND al.title = h.album_name AND al.artist_id = h.artist_id
		WHERE h.song_id IS NULL AND h.artist_id IS NOT NULL AND h.song_name <> ''
		ON CONFLICT (user_id, title, artist_id, album_id) DO NOTHING`)
	if err != nil {
		return fmt.Errorf("creating songs: %w", err)
	}

	_, err = tx.Exec(context.Background(),
		`UPDATE history h SET song_id = s.id
		FROM songs s
		LEFT JOIN albums al ON al.id = s.album_id
		WHERE h.song_id IS NULL AND s.user_id = h.user_id AND s.title = h.song_name
			AND s.artist_id = h.artist_id AND COALESCE(al.title, '') = COALESCE(h.album_name, '')`)
	if err != nil {
		return fmt.Errorf("linking history to songs: %w", err)
	}

	return tx.Commit(context.Background())
}

func GetOrCreateSong(userId int, title string, artistId int, albumId int) (int, bool, error) {
	if title == "" {
		return 0, false, nil
	}

	// a title the user renamed or merged away is the song's current one
	var current string
	err := Pool.QueryRow(context.Background(),
		"SELECT title FROM song_aliases WHERE user_id = $1 AND artist_id = $2 AND name = $3",
		userId, artistId, title).Scan(&current)
	if err == nil {
		title = current
	}

	var id int
	err = Pool.QueryRow(context.Background(),
		`SELECT id FROM songs 
		WHERE user_id = $1 AND title = $2 AND artist_id = $3 
		AND (album_id = $4 OR (album_id IS NULL AND $4 IS NULL))`,
		userId, title, artistId, albumId).Scan(&id)
	if err == nil {
		return id, false, nil
	}

	var albumIdVal pgtype.Int4
	if albumId > 0 {
		albumIdVal = pgtype.Int4{Int: int32(albumId), Status: pgtype.Present}
	} else {
		albumIdVal.Status = pgtype.Null
	}

	err = Pool.QueryRow(context.Background(),
		`INSERT INTO songs (user_id, title, artist_id, album_id) VALUES ($1, $2, $3, $4) 
		ON CONFLICT (user_id, title, artist_id, album_id) DO UPDATE SET album_id = EXCLUDED.album_id
		RETURNING id`,
		userId, title, artistId, albumIdVal).Scan(&id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error creating song: %v\n", err)
		return 0, false, err
	}
	return id, true, nil
}

func GetSongById(id int) (Song, error) {
	var song Song
	err := Pool.QueryRow(context.Background(),
		`SELECT id, user_id, title, COALESCE(artist_id, 0), COALESCE(album_id, 0), COALESCE(duration_ms, 0),
			COALESCE(spotify_id, ''), COALESCE(musicbrainz_id, ''), COALESCE(image_url, '')
		FROM songs WHERE id = $1`,
		id).Scan(&song.Id, &song.UserId, &song.Title, &song.ArtistId, &song.AlbumId,
		&song.DurationMs, &song.SpotifyId, &song.MusicbrainzId, &song.ImageUrl)
	if err != nil {
		return Song{}, err
	}
	return song, nil
}

func GetSongByName(userId int, title string, artistId int) (Song, error) {
	var song Song
	var artistIdVal, albumIdVal pgtype.Int4
	var durationMs *int
	var spotifyIdPg, musicbrainzIdPg pgtype.Text

	var query string
	var args []interface{}
	if artistId > 0 {
		query = `SELECT id, user_id, title, artist_id, album_id, duration_ms, spotify_id, musicbrainz_id 
			FROM songs WHERE user_id = $1 AND title = $2 AND artist_id = $3`
		args = []interface{}{userId, title, artistId}
	} else {
		query = `SELECT id, user_id, title, artist_id, album_id, duration_ms, spotify_id, musicbrainz_id 
			FROM songs WHERE user_id = $1 AND title = $2`
		args = []interface{}{userId, title}
	}

	err := Pool.QueryRow(context.Background(), query, args...).Scan(
		&song.Id, &song.UserId, &song.Title, &artistIdVal, &albumIdVal,
		&durationMs, &spotifyIdPg, &musicbrainzIdPg)
	if err != nil {
		return Song{}, err
	}
	if artistIdVal.Status == pgtype.Present {
		song.ArtistId = int(artistIdVal.Int)
	}
	if albumIdVal.Status == pgtype.Present {
		song.AlbumId = int(albumIdVal.Int)
	}
	if durationMs != nil {
		song.DurationMs = *durationMs
	}
	if spotifyIdPg.Status == pgtype.Present {
		song.SpotifyId = spotifyIdPg.String
	}
	if musicbrainzIdPg.Status == pgtype.Present {
		song.MusicbrainzId = musicbrainzIdPg.String
	}
	return song, nil
}

// Songs with this title, or the same one with or without credits ("(feat. X)"), or the one a
// former title was renamed to, exact matches first; by the artist, unless artistId is 0
func GetSongsByName(userId int, title string, artistId int) ([]Song, error) {
	base, _ := SplitTitle(title)
	query := `SELECT id, user_id, title, artist_id, album_id, duration_ms, spotify_id, musicbrainz_id,
			COALESCE(image_url, '')
		FROM songs WHERE user_id = $1 AND ($4 = 0 OR artist_id = $4) AND (title = $2
			OR ` + baseTitleSQL("title") + ` = $3
			OR title IN (SELECT sa.title FROM song_aliases sa WHERE sa.user_id = $1 AND sa.name = $2
				AND ($4 = 0 OR sa.artist_id = $4)))
		ORDER BY title = $2 DESC, id`
	args := []interface{}{userId, title, base, artistId}

	rows, err := Pool.Query(context.Background(), query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var songs []Song
	for rows.Next() {
		var song Song
		var artistIdVal, albumIdVal pgtype.Int4
		var durationMs *int
		var spotifyIdPg, musicbrainzIdPg pgtype.Text

		err := rows.Scan(
			&song.Id, &song.UserId, &song.Title, &artistIdVal, &albumIdVal,
			&durationMs, &spotifyIdPg, &musicbrainzIdPg, &song.ImageUrl)
		if err != nil {
			return nil, err
		}
		if artistIdVal.Status == pgtype.Present {
			song.ArtistId = int(artistIdVal.Int)
		}
		if albumIdVal.Status == pgtype.Present {
			song.AlbumId = int(albumIdVal.Int)
		}
		if durationMs != nil {
			song.DurationMs = *durationMs
		}
		if spotifyIdPg.Status == pgtype.Present {
			song.SpotifyId = spotifyIdPg.String
		}
		if musicbrainzIdPg.Status == pgtype.Present {
			song.MusicbrainzId = musicbrainzIdPg.String
		}
		songs = append(songs, song)
	}
	return songs, nil
}

// Updates a song's details; its title changes with RenameSong, which also renames its plays
func UpdateSong(id int, durationMs int, spotifyId, musicbrainzId string) error {
	_, err := Pool.Exec(context.Background(),
		`UPDATE songs SET duration_ms = $1, spotify_id = $2, musicbrainz_id = $3 WHERE id = $4`,
		durationMs, spotifyId, musicbrainzId, id)
	return err
}

func UpdateSongImage(id int, imageUrl string) error {
	_, err := Pool.Exec(context.Background(),
		`UPDATE songs SET
			image_source = CASE WHEN $1 = '' THEN NULL ELSE 'custom' END,
			image_fetched_at = NULL,
			image_url = NULLIF($1, '')
		WHERE id = $2`,
		imageUrl, id)
	return err
}

type UserResult struct {
	Username string
	Plays    int
}

// Finds users by name for search: public profiles, plus the viewer themselves
func SearchUsers(viewerId int, query string) ([]UserResult, float64, error) {
	rows, err := Pool.Query(context.Background(),
		`SELECT u.username, (SELECT COUNT(*) FROM history h WHERE h.user_id = u.pk),
			similarity(u.username, $2) AS sim
		FROM users u
		WHERE (u.public_profile OR u.pk = $1)
			AND (similarity(u.username, $2) > 0.2 OR LOWER(u.username) LIKE LOWER($3))
		ORDER BY sim DESC
		LIMIT 5`,
		viewerId, query, "%"+query+"%")
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var users []UserResult
	var maxSim float64
	for rows.Next() {
		var u UserResult
		var sim float64
		if err := rows.Scan(&u.Username, &u.Plays, &sim); err != nil {
			return nil, 0, err
		}
		users = append(users, u)
		maxSim = max(maxSim, sim)
	}
	return users, maxSim, rows.Err()
}

func SearchSongs(userId int, query string) ([]Song, float64, error) {
	likePattern := "%" + query + "%"
	rows, err := Pool.Query(context.Background(),
		`SELECT id, user_id, title, artist_id, album_id, duration_ms, spotify_id, musicbrainz_id, similarity(title, $2) as sim
		FROM songs WHERE user_id = $1 AND (similarity(title, $2) > 0.1 OR LOWER(title) LIKE LOWER($3))
		ORDER BY similarity(title, $2) DESC LIMIT 20`,
		userId, query, likePattern)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var songs []Song
	var maxSim float64
	for rows.Next() {
		var s Song
		var artistIdVal, albumIdVal int
		var durationMsVal *int
		var spotifyIdPg, musicbrainzIdPg pgtype.Text
		var sim float64
		err := rows.Scan(&s.Id, &s.UserId, &s.Title, &artistIdVal, &albumIdVal, &durationMsVal, &spotifyIdPg, &musicbrainzIdPg, &sim)
		if err != nil {
			return nil, 0, err
		}
		s.ArtistId = artistIdVal
		s.AlbumId = albumIdVal
		if durationMsVal != nil {
			s.DurationMs = *durationMsVal
		}
		if spotifyIdPg.Status == pgtype.Present {
			s.SpotifyId = spotifyIdPg.String
		}
		if musicbrainzIdPg.Status == pgtype.Present {
			s.MusicbrainzId = musicbrainzIdPg.String
		}
		songs = append(songs, s)
		if sim > maxSim {
			maxSim = sim
		}
	}
	return songs, maxSim, nil
}

func GetArtistStats(userId, artistId int) (int, error) {
	var count int
	err := Pool.QueryRow(context.Background(),
		"SELECT COUNT(*) FROM history WHERE user_id = $1 AND $2 = ANY(artist_ids)",
		userId, artistId).Scan(&count)
	return count, err
}

type TopArtist struct {
	Artist      Artist
	ListenCount int
}

type TopAlbum struct {
	Id          int
	AlbumName   string
	Artist      string
	CoverUrl    string
	ListenCount int
}

type TopTrack struct {
	SongName    string
	Artist      string
	CoverUrl    string
	ListenCount int
}

func GetTopArtists(userId int, limit int, startDate, endDate *time.Time) ([]TopArtist, error) {
	var err error
	var rows pgx.Rows

	if startDate == nil && endDate == nil {
		rows, err = Pool.Query(context.Background(),
			`SELECT a.id, a.user_id, a.name, a.image_url, a.bio, a.spotify_id, a.musicbrainz_id, COUNT(*) as listen_count
			FROM artists a
			JOIN history h ON h.user_id = a.user_id AND a.id = ANY(h.artist_ids)
			WHERE h.user_id = $1
			GROUP BY a.id
			ORDER BY listen_count DESC
			LIMIT $2`,
			userId, limit)
	} else if startDate != nil && endDate == nil {
		rows, err = Pool.Query(context.Background(),
			`SELECT a.id, a.user_id, a.name, a.image_url, a.bio, a.spotify_id, a.musicbrainz_id, COUNT(*) as listen_count
			FROM artists a
			JOIN history h ON h.user_id = a.user_id AND a.id = ANY(h.artist_ids)
			WHERE h.user_id = $1 AND h.timestamp >= $2
			GROUP BY a.id
			ORDER BY listen_count DESC
			LIMIT $3`,
			userId, startDate, limit)
	} else if startDate == nil && endDate != nil {
		rows, err = Pool.Query(context.Background(),
			`SELECT a.id, a.user_id, a.name, a.image_url, a.bio, a.spotify_id, a.musicbrainz_id, COUNT(*) as listen_count
			FROM artists a
			JOIN history h ON h.user_id = a.user_id AND a.id = ANY(h.artist_ids)
			WHERE h.user_id = $1 AND h.timestamp <= $2
			GROUP BY a.id
			ORDER BY listen_count DESC
			LIMIT $3`,
			userId, endDate, limit)
	} else {
		rows, err = Pool.Query(context.Background(),
			`SELECT a.id, a.user_id, a.name, a.image_url, a.bio, a.spotify_id, a.musicbrainz_id, COUNT(*) as listen_count
			FROM artists a
			JOIN history h ON h.user_id = a.user_id AND a.id = ANY(h.artist_ids)
			WHERE h.user_id = $1 AND h.timestamp >= $2 AND h.timestamp <= $3
			GROUP BY a.id
			ORDER BY listen_count DESC
			LIMIT $4`,
			userId, startDate, endDate, limit)
	}

	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var topArtists []TopArtist
	for rows.Next() {
		var a Artist
		var count int
		var imageUrlPg, bioPg, spotifyIdPg, musicbrainzIdPg pgtype.Text
		err := rows.Scan(&a.Id, &a.UserId, &a.Name, &imageUrlPg, &bioPg, &spotifyIdPg, &musicbrainzIdPg, &count)
		if err != nil {
			return nil, err
		}
		a.ImageUrl = imageUrlPg.String
		a.Bio = bioPg.String
		a.SpotifyId = spotifyIdPg.String
		a.MusicbrainzId = musicbrainzIdPg.String
		topArtists = append(topArtists, TopArtist{Artist: a, ListenCount: count})
	}
	return topArtists, nil
}

func GetTopAlbums(userId int, limit int, startDate, endDate *time.Time) ([]TopAlbum, error) {
	// by the album a play's song is on, so plays count for it however their album or artists
	// were written; plays without a song count by their album text and first artist
	rows, err := Pool.Query(context.Background(),
		`WITH plays AS (
			SELECT s.album_id, h.album_name, h.artist_id, h.artist, COUNT(*) AS n
			FROM history h LEFT JOIN songs s ON s.id = h.song_id
			WHERE h.user_id = $1 AND h.album_name IS NOT NULL AND h.album_name != ''
				AND ($2::timestamptz IS NULL OR h.timestamp >= $2)
				AND ($3::timestamptz IS NULL OR h.timestamp <= $3)
			GROUP BY s.album_id, h.album_name, h.artist_id, h.artist
		)
		SELECT COALESCE(al.title, p.album_name), COALESCE(ar.name, p.artist), COALESCE(al.id, 0),
			COALESCE(al.cover_url, ''), SUM(p.n)::int AS listen_count
		FROM plays p
		LEFT JOIN albums al ON al.id = p.album_id
		LEFT JOIN artists ar ON ar.id = COALESCE(al.artist_id, p.artist_id)
		GROUP BY COALESCE(al.id::text, p.album_name || '|' || COALESCE(p.artist_id::text, p.artist)),
			1, 2, 3, 4
		ORDER BY listen_count DESC
		LIMIT $4`,
		userId, startDate, endDate, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var topAlbums []TopAlbum
	for rows.Next() {
		var a TopAlbum
		if err := rows.Scan(&a.AlbumName, &a.Artist, &a.Id, &a.CoverUrl, &a.ListenCount); err != nil {
			return nil, err
		}
		topAlbums = append(topAlbums, a)
	}
	return topAlbums, nil
}

func GetTopTracks(userId int, limit int, startDate, endDate *time.Time) ([]TopTrack, error) {
	// a song counts once whatever its title credits and however its artists were listed: by its
	// title without credits and its first artist (titles are only parsed once per distinct play)
	rows, err := Pool.Query(context.Background(),
		`WITH plays AS (
			SELECT h.song_name, h.artist_id, h.artist, MAX(COALESCE(s.image_url, al.cover_url)) AS cover,
				COUNT(*) AS n
			FROM history h
			LEFT JOIN songs s ON s.id = h.song_id
			LEFT JOIN albums al ON al.id = s.album_id
			WHERE h.user_id = $1
				AND ($2::timestamptz IS NULL OR h.timestamp >= $2)
				AND ($3::timestamptz IS NULL OR h.timestamp <= $3)
			GROUP BY h.song_name, h.artist_id, h.artist
		)
		SELECT `+baseTitleSQL("p.song_name")+` AS title, COALESCE(a.name, p.artist) AS artist,
			COALESCE(MAX(p.cover), ''), SUM(p.n)::int AS listen_count
		FROM plays p LEFT JOIN artists a ON a.id = p.artist_id
		GROUP BY 1, 2
		ORDER BY listen_count DESC
		LIMIT $4`,
		userId, startDate, endDate, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var topTracks []TopTrack
	for rows.Next() {
		var t TopTrack
		if err := rows.Scan(&t.SongName, &t.Artist, &t.CoverUrl, &t.ListenCount); err != nil {
			return nil, err
		}
		topTracks = append(topTracks, t)
	}
	return topTracks, nil
}

func GetSongStats(userId, songId int) (int, error) {
	var count int
	err := Pool.QueryRow(context.Background(),
		"SELECT COUNT(*) FROM history WHERE user_id = $1 AND song_id = $2",
		userId, songId).Scan(&count)
	return count, err
}

var (
	ErrArtistNotFound  = errors.New("artist not found")
	ErrArtistNameTaken = errors.New("another artist already has that name")
	ErrDuplicatePlays  = errors.New("some plays would become duplicates")
)

// What a rename or merge does about plays that would become duplicates: the same listen saved
// under two spellings of the artist, which would read the same (same song, artist and time)
type DuplicatePlays int

const (
	// change nothing and return ErrDuplicatePlays with their count, if there are any
	AbortOnDuplicates DuplicatePlays = iota
	// delete all but one of each, keeping the one with a play length, then the first saved
	RemoveDuplicates
	// change nothing, only count them
	CountDuplicates
)

// Moves everything filed under one of a user's artists to another, deletes the first and names
// the one kept. Albums and songs the two share are folded together, and the kept artist takes
// over any image, bio or IDs it lacks. Plays scrobbled under either old name are renamed too,
// handling the duplicates that creates as dup says. Returns how many plays were (or would be)
// removed as duplicates.
func MergeArtists(userId, fromArtistId, toArtistId int, name string, dup DuplicatePlays) (int, error) {
	ctx := context.Background()
	if fromArtistId == toArtistId {
		return 0, errors.New("cannot merge an artist into itself")
	}
	tx, err := Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx,
		"SELECT name FROM artists WHERE user_id = $1 AND id IN ($2, $3) FOR UPDATE",
		userId, fromArtistId, toArtistId)
	if err != nil {
		return 0, err
	}
	oldNames, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	if len(oldNames) != 2 {
		return 0, ErrArtistNotFound
	}
	if err := mergeArtistsTx(ctx, tx, userId, fromArtistId, toArtistId); err != nil {
		return 0, err
	}
	removed, err := renameArtistTx(ctx, tx, userId, toArtistId, oldNames, name, dup)
	if err != nil {
		return removed, err
	}
	return removed, finish(ctx, tx, dup)
}

// Moves one artist's albums, songs and play credits to another and deletes it; see MergeArtists
func mergeArtistsTx(ctx context.Context, tx pgx.Tx, userId, fromArtistId, toArtistId int) error {
	// each song's (artist, album) once the merge is done, with the duplicates that creates
	// pointed at one song to keep, preferring the kept artist's own
	all := []any{userId, fromArtistId, toArtistId}
	user := []any{userId}
	steps := []struct {
		what, sql string
		args      []any
	}{
		{"mapping songs", `CREATE TEMP TABLE merge_songs ON COMMIT DROP AS
			WITH twin AS (
				SELECT f.id AS from_album, t.id AS to_album
				FROM albums f JOIN albums t ON t.user_id = f.user_id AND t.title = f.title AND t.artist_id = $3
				WHERE f.user_id = $1 AND f.artist_id = $2
			), keyed AS (
				SELECT s.id, s.title,
					CASE WHEN s.artist_id = $2 THEN $3 ELSE s.artist_id END AS artist_id,
					COALESCE(tw.to_album, s.album_id) AS album_id,
					s.artist_id = $3 AND tw.to_album IS NULL AS own
				FROM songs s LEFT JOIN twin tw ON tw.from_album = s.album_id
				WHERE s.user_id = $1
			)
			SELECT id, artist_id, album_id, first_value(id) OVER (
				PARTITION BY title, artist_id, album_id ORDER BY own DESC, id) AS keep
			FROM keyed`, all},
		{"relinking plays to kept songs", `UPDATE history h SET song_id = m.keep
			FROM merge_songs m WHERE h.user_id = $1 AND h.song_id = m.id AND m.id <> m.keep`, user},
		{"deleting duplicate songs", `DELETE FROM songs
			WHERE user_id = $1 AND id IN (SELECT id FROM merge_songs WHERE id <> keep)`, user},
		{"moving songs", `UPDATE songs s SET artist_id = m.artist_id, album_id = m.album_id
			FROM merge_songs m
			WHERE s.user_id = $1 AND s.id = m.id
				AND (s.artist_id IS DISTINCT FROM m.artist_id OR s.album_id IS DISTINCT FROM m.album_id)`, user},
		{"filling in shared albums", `UPDATE albums t SET
				cover_url = COALESCE(t.cover_url, f.cover_url),
				cover_source = CASE WHEN t.cover_url IS NULL THEN f.cover_source ELSE t.cover_source END,
				cover_fetched_at = CASE WHEN t.cover_url IS NULL THEN f.cover_fetched_at ELSE t.cover_fetched_at END,
				spotify_id = COALESCE(NULLIF(t.spotify_id, ''), f.spotify_id),
				musicbrainz_id = COALESCE(NULLIF(t.musicbrainz_id, ''), f.musicbrainz_id)
			FROM albums f
			WHERE f.user_id = $1 AND f.artist_id = $2 AND t.user_id = $1 AND t.artist_id = $3 AND t.title = f.title`, all},
		{"moving aliases of duplicate albums", `UPDATE album_aliases aa SET album_id = t.id
			FROM albums f JOIN albums t ON t.user_id = f.user_id AND t.title = f.title AND t.artist_id = $3
			WHERE aa.album_id = f.id AND f.user_id = $1 AND f.artist_id = $2`, all},
		// album aliases are by artist; the kept artist's own ones win
		{"dropping clashing album aliases", `DELETE FROM album_aliases a WHERE a.user_id = $1 AND a.artist_id = $2
			AND EXISTS (SELECT 1 FROM album_aliases b WHERE b.user_id = $1 AND b.artist_id = $3 AND b.name = a.name)`, all},
		{"moving album aliases", `UPDATE album_aliases SET artist_id = $3 WHERE user_id = $1 AND artist_id = $2`, all},
		{"dropping clashing song aliases", `DELETE FROM song_aliases a WHERE a.user_id = $1 AND a.artist_id = $2
			AND EXISTS (SELECT 1 FROM song_aliases b WHERE b.user_id = $1 AND b.artist_id = $3 AND b.name = a.name)`, all},
		{"moving song aliases", `UPDATE song_aliases SET artist_id = $3 WHERE user_id = $1 AND artist_id = $2`, all},
		{"deleting duplicate albums", `DELETE FROM albums f USING albums t
			WHERE f.user_id = $1 AND f.artist_id = $2 AND t.user_id = $1 AND t.artist_id = $3 AND t.title = f.title`, all},
		{"moving albums", `UPDATE albums SET artist_id = $3 WHERE user_id = $1 AND artist_id = $2`, all},
		{"moving plays", `UPDATE history SET artist_id = $3 WHERE user_id = $1 AND artist_id = $2`, all},
		// a play credited to both artists lists the kept one once, where it first appeared
		{"moving play credits", `UPDATE history SET artist_ids = ARRAY(
				SELECT x FROM unnest(array_replace(artist_ids, $2, $3)) WITH ORDINALITY u(x, i)
				GROUP BY x ORDER BY min(i))
			WHERE user_id = $1 AND $2 = ANY(artist_ids)`, all},
		{"filling in the kept artist", `UPDATE artists t SET
				image_url = COALESCE(t.image_url, f.image_url),
				image_source = CASE WHEN t.image_url IS NULL THEN f.image_source ELSE t.image_source END,
				image_fetched_at = CASE WHEN t.image_url IS NULL THEN f.image_fetched_at ELSE t.image_fetched_at END,
				bio = COALESCE(NULLIF(t.bio, ''), f.bio),
				spotify_id = COALESCE(NULLIF(t.spotify_id, ''), f.spotify_id),
				musicbrainz_id = COALESCE(NULLIF(t.musicbrainz_id, ''), f.musicbrainz_id)
			FROM artists f WHERE t.user_id = $1 AND t.id = $3 AND f.id = $2`, all},
		{"moving aliases", `UPDATE artist_aliases SET artist_id = $3 WHERE user_id = $1 AND artist_id = $2`, all},
		{"deleting the merged artist", `DELETE FROM artists WHERE user_id = $1 AND id = $2`, all[:2]},
		// so another merge can run in the same transaction
		{"cleaning up", `DROP TABLE merge_songs`, nil},
	}
	for _, s := range steps {
		if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
			return fmt.Errorf("%s: %w", s.what, err)
		}
	}
	return nil
}

// Commits a rename or merge, unless it was only counting duplicates
func finish(ctx context.Context, tx pgx.Tx, dup DuplicatePlays) error {
	if dup == CountDuplicates {
		return nil
	}
	return tx.Commit(ctx)
}

// Renames one of a user's artists, and their plays scrobbled under its old name, handling plays
// that become duplicates as dup says (see MergeArtists). Scrobbles still using the old name are
// filed under the artist from now on.
func RenameArtist(userId, artistId int, name string, dup DuplicatePlays) (int, error) {
	ctx := context.Background()
	tx, err := Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	var oldName string
	err = tx.QueryRow(ctx, "SELECT name FROM artists WHERE user_id = $1 AND id = $2 FOR UPDATE",
		userId, artistId).Scan(&oldName)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrArtistNotFound
	}
	if err != nil {
		return 0, err
	}
	if oldName == name {
		return 0, nil
	}
	removed, err := renameArtistTx(ctx, tx, userId, artistId, []string{oldName}, name, dup)
	if err != nil {
		return removed, err
	}
	return removed, finish(ctx, tx, dup)
}

// Gives an artist its new name, keeps the old ones as aliases and rewrites plays naming them
func renameArtistTx(ctx context.Context, tx pgx.Tx, userId, artistId int, oldNames []string,
	name string, dup DuplicatePlays) (int, error) {
	_, err := tx.Exec(ctx, "UPDATE artists SET name = $1 WHERE id = $2", name, artistId)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return 0, ErrArtistNameTaken
	}
	if err != nil {
		return 0, fmt.Errorf("renaming the artist: %w", err)
	}

	// rules for plays of the old names now apply to the new one
	_, err = tx.Exec(ctx,
		`DELETE FROM play_rules p WHERE p.user_id = $1 AND p.artist = ANY($2) AND EXISTS (
			SELECT 1 FROM play_rules q WHERE q.user_id = $1 AND q.artist = $3 AND q.album = p.album AND q.title = p.title)`,
		userId, oldNames, name)
	if err == nil {
		_, err = tx.Exec(ctx, "UPDATE play_rules SET artist = $3 WHERE user_id = $1 AND artist = ANY($2)",
			userId, oldNames, name)
	}
	if err != nil {
		return 0, fmt.Errorf("moving rules: %w", err)
	}
	for _, table := range []string{"artist_aliases", "artist_splits"} {
		_, err = tx.Exec(ctx, "DELETE FROM "+table+" WHERE user_id = $1 AND name = $2", userId, name)
		if err != nil {
			return 0, fmt.Errorf("clearing the new name's alias: %w", err)
		}
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO artist_aliases (user_id, name, artist_id)
		SELECT $1, n, $2 FROM unnest($4::text[]) n WHERE n <> $3
		ON CONFLICT (user_id, name) DO UPDATE SET artist_id = EXCLUDED.artist_id`,
		userId, artistId, name, oldNames)
	if err != nil {
		return 0, fmt.Errorf("saving aliases: %w", err)
	}

	removed, err := rewritePlayArtists(ctx, tx, userId, oldNames)
	if err != nil {
		return 0, fmt.Errorf("renaming plays: %w", err)
	}
	if removed > 0 && dup == AbortOnDuplicates {
		return removed, ErrDuplicatePlays
	}
	return removed, nil
}

// Rewrites the artist text of plays mentioning any of names as it would be saved now (see
// ArtistNames.Canonical), deleting all but one of any plays that then read the same. Returns how
// many were deleted.
func rewritePlayArtists(ctx context.Context, tx pgx.Tx, userId int, names []string) (int, error) {
	artistNames, err := loadArtistNames(ctx, tx, userId)
	if err != nil {
		return 0, err
	}
	patterns := make([]string, len(names))
	for i, n := range names {
		patterns[i] = "%" + escapeLike(n) + "%"
	}
	rows, err := tx.Query(ctx, "SELECT id, artist FROM history WHERE user_id = $1 AND artist LIKE ANY($2)",
		userId, patterns)
	if err != nil {
		return 0, err
	}
	var ids []int
	var texts []string
	for rows.Next() {
		var id int
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			rows.Close()
			return 0, err
		}
		if canonical := artistNames.Canonical(text); canonical != text {
			ids = append(ids, id)
			texts = append(texts, canonical)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}

	return rewritePlays(ctx, tx, userId, "artist", ids, texts)
}

// Sets column (artist or song_name) of the plays ids to values, deleting all but one of any
// plays that then read the same (same song title, artist and time: the same listen saved twice),
// keeping one with a play length, then the first saved. Returns how many were deleted.
func rewritePlays(ctx context.Context, tx pgx.Tx, userId int, column string, ids []int, values []string) (int, error) {
	if column != "artist" && column != "song_name" {
		return 0, fmt.Errorf("can't rewrite plays' %s", column)
	}
	if len(ids) == 0 {
		return 0, nil
	}
	_, err := tx.Exec(ctx,
		`CREATE TEMP TABLE play_rewrites ON COMMIT DROP AS
		SELECT * FROM unnest($1::int[], $2::text[]) AS r(id, value)`,
		ids, values)
	if err != nil {
		return 0, err
	}
	// each rewritten play with any plays (rewritten or not) it would then read the same as
	song, artist := "h.song_name", "COALESCE(r.value, h.artist)"
	other := "h2.song_name = h.song_name AND r2.value = h.artist"
	if column == "song_name" {
		song, artist = "COALESCE(r.value, h.song_name)", "h.artist"
		other = "r2.value = h.song_name AND h2.artist = h.artist"
	}
	tag, err := tx.Exec(ctx,
		`WITH plays AS (
			SELECT h.id, `+song+` AS song_name, h.timestamp, `+artist+` AS artist, h.ms_played
			FROM history h LEFT JOIN play_rewrites r ON r.id = h.id
			WHERE h.user_id = $1 AND (r.id IS NOT NULL OR EXISTS (
				SELECT 1 FROM play_rewrites r2 JOIN history h2 ON h2.id = r2.id
				WHERE h2.timestamp = h.timestamp AND `+other+`))
		), ranked AS (
			SELECT id, row_number() OVER (PARTITION BY song_name, timestamp, artist
				ORDER BY COALESCE(ms_played, 0) > 0 DESC, id) AS n
			FROM plays
		)
		DELETE FROM history WHERE id IN (SELECT id FROM ranked WHERE n > 1)`,
		userId)
	if err != nil {
		return 0, fmt.Errorf("removing duplicates: %w", err)
	}
	_, err = tx.Exec(ctx, "UPDATE history h SET "+column+" = r.value FROM play_rewrites r WHERE h.id = r.id")
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, "DROP TABLE play_rewrites")
	return int(tag.RowsAffected()), err
}

// The artists credited on songs, as a page heading lists them: each one credited on most plays
// of at least one of the songs (so a credit only one scrobbler adds, like a songwriter, isn't),
// mainArtist first, then by plays. Titles count as one song in any case, so a song saved in two
// cases isn't two chances for a stray credit.
func CreditedArtists(userId, mainArtist int, songIds []int) ([]string, error) {
	rows, err := Pool.Query(context.Background(),
		`WITH plays AS (
			SELECT lower(song_name) AS song, count(*) AS n FROM history
			WHERE user_id = $1 AND song_id = ANY($2) GROUP BY 1
		), credits AS (
			SELECT lower(h.song_name) AS song, c.id AS artist_id, count(*) AS n
			FROM history h, unnest(h.artist_ids) AS c(id)
			WHERE h.user_id = $1 AND h.song_id = ANY($2)
			GROUP BY 1, 2
		)
		SELECT a.name FROM credits c
		JOIN plays p ON p.song = c.song
		JOIN artists a ON a.id = c.artist_id
		WHERE c.n * 2 > p.n
		GROUP BY a.id, a.name
		ORDER BY a.id = $3 DESC, sum(c.n) DESC, a.name`,
		userId, songIds, mainArtist)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// The songs on an album
func AlbumSongIds(albumId int) ([]int, error) {
	rows, err := Pool.Query(context.Background(), "SELECT id FROM songs WHERE album_id = $1", albumId)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

// A page of a user's full history, newest first, with each play's artwork
func GetHistory(userId, limit, offset int) ([]ScrobbleEntry, error) {
	rows, err := Pool.Query(context.Background(),
		`SELECT h.id, h.timestamp, h.song_name, COALESCE(h.album_name, ''),
			COALESCE((SELECT name FROM artists WHERE id = h.artist_id), h.artist),
			h.artist_ids, COALESCE(s.image_url, al.cover_url, '')
		FROM history h
		LEFT JOIN songs s ON s.id = h.song_id
		LEFT JOIN albums al ON al.id = s.album_id
		WHERE h.user_id = $1
		ORDER BY h.timestamp DESC LIMIT $2 OFFSET $3`,
		userId, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []ScrobbleEntry
	for rows.Next() {
		var e ScrobbleEntry
		err := rows.Scan(&e.Id, &e.Timestamp, &e.SongName, &e.AlbumName, &e.ArtistName, &e.ArtistIds, &e.CoverUrl)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

func GetHistoryForArtist(userId, artistId int, limit, offset int) ([]ScrobbleEntry, error) {
	rows, err := Pool.Query(context.Background(),
		`SELECT h.id, h.timestamp, h.song_name, h.album_name, h.ms_played, h.platform,
			(SELECT name FROM artists WHERE id = h.artist_id) as artist_name,
			h.artist_ids, COALESCE(s.image_url, al.cover_url, '')
		FROM history h
		LEFT JOIN songs s ON s.id = h.song_id
		LEFT JOIN albums al ON al.id = s.album_id
		WHERE h.user_id = $1 AND $2 = ANY(h.artist_ids)
		ORDER BY h.timestamp DESC LIMIT $3 OFFSET $4`,
		userId, artistId, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []ScrobbleEntry
	for rows.Next() {
		var e ScrobbleEntry
		err := rows.Scan(&e.Id, &e.Timestamp, &e.SongName, &e.AlbumName, &e.MsPlayed, &e.Platform, &e.ArtistName,
			&e.ArtistIds, &e.CoverUrl)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, nil
}

func GetHistoryForSong(userId, songId int, limit, offset int) ([]ScrobbleEntry, error) {
	rows, err := Pool.Query(context.Background(),
		`SELECT h.timestamp, h.song_name, h.album_name, h.ms_played, h.platform,
			(SELECT name FROM artists WHERE id = h.artist_id) as artist_name,
			h.artist_ids
		FROM history h WHERE h.user_id = $1 AND h.song_id = $2 
		ORDER BY h.timestamp DESC LIMIT $3 OFFSET $4`,
		userId, songId, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []ScrobbleEntry
	for rows.Next() {
		var e ScrobbleEntry
		err := rows.Scan(&e.Timestamp, &e.SongName, &e.AlbumName, &e.MsPlayed, &e.Platform, &e.ArtistName, &e.ArtistIds)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, nil
}

type ScrobbleEntry struct {
	Id         int
	Timestamp  time.Time
	SongName   string
	ArtistName string
	AlbumName  string
	MsPlayed   int
	Platform   string
	ArtistIds  []int
	CoverUrl   string
}

func MigrateHistoryEntities() error {
	rows, err := Pool.Query(context.Background(),
		`SELECT DISTINCT h.user_id, h.artist, h.song_name, h.album_name 
		FROM history h 
		WHERE h.artist_id IS NULL OR h.song_id IS NULL`)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error fetching history for migration: %v\n", err)
		return err
	}
	defer rows.Close()

	type UniqueEntity struct {
		UserId   int
		Artist   string
		SongName string
		Album    string
	}

	var entities []UniqueEntity
	seen := make(map[string]bool)
	for rows.Next() {
		var r UniqueEntity
		if err := rows.Scan(&r.UserId, &r.Artist, &r.SongName, &r.Album); err != nil {
			continue
		}
		key := fmt.Sprintf("%d-%s-%s-%s", r.UserId, r.Artist, r.SongName, r.Album)
		if !seen[key] {
			seen[key] = true
			entities = append(entities, r)
		}
	}

	artistIds := make(map[string]int)
	albumIds := make(map[string]int)

	for _, e := range entities {
		if e.Artist == "" {
			continue
		}
		key := fmt.Sprintf("%d-%s", e.UserId, e.Artist)
		if _, exists := artistIds[key]; !exists {
			id, _, err := GetOrCreateArtist(e.UserId, e.Artist)
			if err != nil {
				continue
			}
			artistIds[key] = id
		}
	}

	for _, e := range entities {
		if e.Album == "" || e.Artist == "" {
			continue
		}
		artistKey := fmt.Sprintf("%d-%s", e.UserId, e.Artist)
		artistId, ok := artistIds[artistKey]
		if !ok {
			continue
		}
		albumKey := fmt.Sprintf("%d-%s-%d", e.UserId, e.Album, artistId)
		if _, exists := albumIds[albumKey]; !exists {
			id, _, err := GetOrCreateAlbum(e.UserId, e.Album, artistId)
			if err != nil {
				continue
			}
			albumIds[albumKey] = id
		}
	}

	for _, e := range entities {
		if e.SongName == "" || e.Artist == "" {
			continue
		}
		artistKey := fmt.Sprintf("%d-%s", e.UserId, e.Artist)
		artistId, ok := artistIds[artistKey]
		if !ok {
			continue
		}

		var albumId int
		if e.Album != "" {
			albumKey := fmt.Sprintf("%d-%s-%d", e.UserId, e.Album, artistId)
			albumId = albumIds[albumKey]
		}

		songId, _, err := GetOrCreateSong(e.UserId, e.SongName, artistId, albumId)
		if err != nil {
			continue
		}

		_, err = Pool.Exec(context.Background(),
			`UPDATE history SET artist_id = $1, song_id = $2 
			WHERE user_id = $3 AND artist = $4 AND song_name = $5 
			AND (artist_id IS NULL OR song_id IS NULL)`,
			artistId, songId, e.UserId, e.Artist, e.SongName)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error updating history entity IDs: %v\n", err)
		}
	}

	return nil
}

func GetAlbumStats(userId, albumId int) (int, error) {
	var count int
	err := Pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM history h 
		JOIN songs s ON h.song_id = s.id 
		WHERE h.user_id = $1 AND s.album_id = $2`,
		userId, albumId).Scan(&count)
	return count, err
}

func GetHistoryForAlbum(userId, albumId int, limit, offset int) ([]ScrobbleEntry, error) {
	rows, err := Pool.Query(context.Background(),
		`SELECT h.id, h.timestamp, h.song_name, h.album_name, h.ms_played, h.platform,
			(SELECT name FROM artists WHERE id = h.artist_id) as artist_name,
			h.artist_ids
		FROM history h
		JOIN songs s ON h.song_id = s.id
		WHERE h.user_id = $1 AND s.album_id = $2 
		ORDER BY h.timestamp DESC LIMIT $3 OFFSET $4`,
		userId, albumId, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []ScrobbleEntry
	for rows.Next() {
		var e ScrobbleEntry
		err := rows.Scan(&e.Id, &e.Timestamp, &e.SongName, &e.AlbumName, &e.MsPlayed, &e.Platform, &e.ArtistName, &e.ArtistIds)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, nil
}

func GetSongStatsForSongs(userId int, songIds []int) (int, error) {
	if len(songIds) == 0 {
		return 0, nil
	}
	var count int
	err := Pool.QueryRow(context.Background(),
		"SELECT COUNT(*) FROM history WHERE user_id = $1 AND song_id = ANY($2)",
		userId, songIds).Scan(&count)
	return count, err
}

func GetHistoryForSongs(userId int, songIds []int, limit, offset int) ([]ScrobbleEntry, error) {
	if len(songIds) == 0 {
		return []ScrobbleEntry{}, nil
	}
	rows, err := Pool.Query(context.Background(),
		`SELECT h.id, h.timestamp, h.song_name, h.album_name, h.ms_played, h.platform,
			(SELECT name FROM artists WHERE id = h.artist_id) as artist_name,
			h.artist_ids
		FROM history h WHERE h.user_id = $1 AND h.song_id = ANY($2) 
		ORDER BY h.timestamp DESC LIMIT $3 OFFSET $4`,
		userId, songIds, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []ScrobbleEntry
	for rows.Next() {
		var e ScrobbleEntry
		err := rows.Scan(&e.Id, &e.Timestamp, &e.SongName, &e.AlbumName, &e.MsPlayed, &e.Platform, &e.ArtistName, &e.ArtistIds)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, nil
}

func DeleteHistoryByIds(userId int, ids []int) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := Pool.Exec(context.Background(),
		`DELETE FROM history WHERE user_id = $1 AND id = ANY($2)`,
		userId, ids)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error deleting history: %v\n", err)
		return err
	}
	return nil
}
