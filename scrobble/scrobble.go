package scrobble

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"muzi/db"

	"github.com/jackc/pgtype"
	"github.com/jackc/pgx/v5/pgconn"
)

const DuplicateToleranceSeconds = 20

type Scrobble struct {
	UserId    int
	Timestamp time.Time
	SongName  string
	Artist    string
	Album     string
	MsPlayed  int
	Platform  string
	Source    string
	// Artist names one artist even if it contains a comma, for sources that list artists apart
	SingleArtist bool
}

type NowPlaying struct {
	UserId    int
	SongName  string
	Artist    string
	Album     string
	MsPlayed  int
	Platform  string
	UpdatedAt time.Time
}

// What each user is playing, by source. Handlers and the Spotify poller use it at once, so it's
// only touched with nowPlayingMu held.
var (
	nowPlaying   = make(map[int]map[string]NowPlaying)
	nowPlayingMu sync.Mutex
)

// How long a now-playing track counts as playing when its length isn't known; ListenBrainz uses
// the same
const nowPlayingFallback = 10 * time.Minute

func GenerateAPIKey() (string, error) {
	bytes := make([]byte, 16)
	_, err := rand.Read(bytes)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes), nil
}

func GenerateAPISecret() (string, error) {
	bytes := make([]byte, 16)
	_, err := rand.Read(bytes)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes), nil
}

func GenerateSessionKey() (string, error) {
	bytes := make([]byte, 16)
	_, err := rand.Read(bytes)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes), nil
}

func GetUserByAPIKey(apiKey string) (int, string, error) {
	if apiKey == "" {
		return 0, "", fmt.Errorf("empty API key")
	}

	var userId int
	var username string
	err := db.Pool.QueryRow(context.Background(),
		"SELECT pk, username FROM users WHERE api_key = $1", apiKey).Scan(&userId, &username)
	if err != nil {
		return 0, "", err
	}
	return userId, username, nil
}

func GetUserByUsername(username string) (int, error) {
	if username == "" {
		return 0, fmt.Errorf("empty username")
	}

	var userId int
	err := db.Pool.QueryRow(context.Background(),
		"SELECT pk FROM users WHERE username = $1", username).Scan(&userId)
	if err != nil {
		return 0, err
	}
	return userId, nil
}

func GetUserBySessionKey(sessionKey string) (int, string, error) {
	if sessionKey == "" {
		return 0, "", fmt.Errorf("empty session key")
	}

	var userId int
	var username string
	err := db.Pool.QueryRow(context.Background(),
		"SELECT pk, username FROM users WHERE lastfm_session_key = $1", sessionKey).Scan(&userId, &username)
	if err != nil {
		return 0, "", err
	}
	return userId, username, nil
}

func SaveScrobble(scrobble Scrobble) error {
	names, err := db.LoadNames(scrobble.UserId)
	if err != nil {
		return err
	}
	var artistNames []string
	scrobble.Artist, scrobble.SongName, scrobble.Album, artistNames = names.Play(
		scrobble.Artist, scrobble.SongName, scrobble.Album, scrobble.SingleArtist)

	exists, err := checkDuplicate(
		scrobble.UserId,
		scrobble.Artist,
		scrobble.SongName,
		scrobble.Timestamp,
	)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("duplicate scrobble")
	}

	artistIds, err := getOrCreateArtists(scrobble.UserId, artistNames)
	if err != nil {
		return err
	}

	primaryArtistId := 0
	if len(artistIds) > 0 {
		primaryArtistId = artistIds[0]
	}

	var albumId int
	scrobble.Album = names.Albums.Canonical(primaryArtistId, scrobble.Album)
	if scrobble.Album != "" {
		albumId, _, err = db.GetOrCreateAlbum(scrobble.UserId, scrobble.Album, primaryArtistId)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error getting/creating album: %v\n", err)
			return err
		}
	}

	songId, _, err := db.GetOrCreateSong(
		scrobble.UserId,
		scrobble.SongName,
		primaryArtistId,
		albumId,
	)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error getting/creating song: %v\n", err)
		return err
	}

	_, err = db.Pool.Exec(
		context.Background(),
		`INSERT INTO history (user_id, timestamp, song_name, artist, album_name, ms_played, platform, artist_id, song_id, artist_ids)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (user_id, song_name, artist, timestamp) DO NOTHING`,
		scrobble.UserId,
		scrobble.Timestamp,
		scrobble.SongName,
		scrobble.Artist,
		scrobble.Album,
		scrobble.MsPlayed,
		scrobble.Platform,
		primaryArtistId,
		songId,
		artistIds,
	)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error saving scrobble: %v\n", err)
		return err
	}
	return nil
}

func getOrCreateArtists(userId int, artistNames []string) ([]int, error) {
	var artistIds []int
	for _, name := range artistNames {
		id, _, err := db.GetOrCreateArtist(userId, name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error getting/creating artist: %v\n", err)
			return nil, err
		}
		artistIds = append(artistIds, id)
	}
	return artistIds, nil
}

func SaveScrobbles(scrobbles []Scrobble) (int, int, error) {
	if len(scrobbles) == 0 {
		return 0, 0, nil
	}

	accepted := 0
	ignored := 0

	batchSize := 100
	for i := 0; i < len(scrobbles); i += batchSize {
		end := i + batchSize
		if end > len(scrobbles) {
			end = len(scrobbles)
		}

		for _, scrobble := range scrobbles[i:end] {
			err := SaveScrobble(scrobble)
			if err != nil {
				if err.Error() == "duplicate scrobble" {
					ignored++
				} else {
					fmt.Fprintf(os.Stderr, "Error saving scrobble: %v\n", err)
				}
				continue
			}
			accepted++
		}
	}

	return accepted, ignored, nil
}

func checkDuplicate(userId int, artist, songName string, timestamp time.Time) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(context.Background(),
		`SELECT EXISTS(
			SELECT 1 FROM history 
			WHERE user_id = $1 
			AND artist = $2 
			AND song_name = $3 
			AND ABS(EXTRACT(EPOCH FROM (timestamp - $4))) < $5
		)`,
		userId, artist, songName, timestamp, DuplicateToleranceSeconds).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists, nil
}

func UpdateNowPlaying(np NowPlaying) {
	nowPlayingMu.Lock()
	defer nowPlayingMu.Unlock()
	if nowPlaying[np.UserId] == nil {
		nowPlaying[np.UserId] = make(map[string]NowPlaying)
	}
	nowPlaying[np.UserId][np.Platform] = np
}

// What a user is playing, from the first source that says so: Last.fm-compatible clients,
// Spotify, then ListenBrainz clients. A track stops counting once it would have ended (MsPlayed
// holds its length), so one a client never said it finished doesn't stay "playing".
func GetNowPlaying(userId int) (NowPlaying, bool) {
	nowPlayingMu.Lock()
	defer nowPlayingMu.Unlock()
	for _, platform := range []string{"lastfm_api", "spotify", "listenbrainz"} {
		np, ok := nowPlaying[userId][platform]
		if !ok || np.SongName == "" {
			continue
		}
		length := nowPlayingFallback
		if np.MsPlayed > 0 {
			length = time.Duration(np.MsPlayed) * time.Millisecond
		}
		if time.Since(np.UpdatedAt) > length {
			delete(nowPlaying[userId], platform)
			continue
		}
		return np, true
	}
	return NowPlaying{}, false
}

func ClearNowPlaying(userId int) {
	nowPlayingMu.Lock()
	defer nowPlayingMu.Unlock()
	delete(nowPlaying, userId)
}

func ClearNowPlayingPlatform(userId int, platform string) {
	nowPlayingMu.Lock()
	defer nowPlayingMu.Unlock()
	if nowPlaying[userId] != nil {
		delete(nowPlaying[userId], platform)
	}
}

func GetUserSpotifyCredentials(
	userId int,
) (clientId, clientSecret, accessToken, refreshToken string, expiresAt time.Time, err error) {
	var clientIdPg, clientSecretPg, accessTokenPg, refreshTokenPg pgtype.Text
	var expiresAtPg pgtype.Timestamptz
	err = db.Pool.QueryRow(context.Background(),
		`SELECT spotify_client_id, spotify_client_secret, spotify_access_token, 
			spotify_refresh_token, spotify_token_expires 
		FROM users WHERE pk = $1`,
		userId).Scan(&clientIdPg, &clientSecretPg, &accessTokenPg, &refreshTokenPg, &expiresAtPg)
	if err != nil {
		return "", "", "", "", time.Time{}, err
	}

	if clientIdPg.Status == pgtype.Present {
		clientId = clientIdPg.String
	}
	if clientSecretPg.Status == pgtype.Present {
		clientSecret = clientSecretPg.String
	}
	if accessTokenPg.Status == pgtype.Present {
		accessToken = accessTokenPg.String
	}
	if refreshTokenPg.Status == pgtype.Present {
		refreshToken = refreshTokenPg.String
	}
	if expiresAtPg.Status == pgtype.Present {
		expiresAt = expiresAtPg.Time
	}

	return clientId, clientSecret, accessToken, refreshToken, expiresAt, nil
}

func UpdateUserSpotifyTokens(userId int, accessToken, refreshToken string, expiresIn int) error {
	expiresAt := time.Now().Add(time.Duration(expiresIn) * time.Second)
	_, err := db.Pool.Exec(context.Background(),
		`UPDATE users SET 
			spotify_access_token = $1, 
			spotify_refresh_token = $2, 
			spotify_token_expires = $3
		WHERE pk = $4`,
		accessToken, refreshToken, expiresAt, userId)
	return err
}

func UpdateUserSpotifyCheck(userId int) error {
	_, err := db.Pool.Exec(context.Background(),
		`UPDATE users SET last_spotify_check = $1 WHERE pk = $2`,
		time.Now(), userId)
	return err
}

func GetUsersWithSpotify() ([]int, error) {
	rows, err := db.Pool.Query(
		context.Background(),
		// only users who completed "Connect Spotify"; saved client credentials alone can't read playback
		`SELECT pk FROM users
		WHERE NULLIF(spotify_client_id, '') IS NOT NULL AND NULLIF(spotify_client_secret, '') IS NOT NULL
			AND NULLIF(spotify_refresh_token, '') IS NOT NULL`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var userIds []int
	for rows.Next() {
		var userId int
		if err := rows.Scan(&userId); err != nil {
			return nil, err
		}
		userIds = append(userIds, userId)
	}
	return userIds, nil
}

type User struct {
	Pk                  int
	Username            string
	Bio                 string
	Pfp                 string
	AllowDuplicateEdits bool
	ApiKey              *string
	ApiSecret           *string
	SpotifyClientId     *string
	SpotifyClientSecret *string
	Settings            UserSettings
}

type UserSettings struct {
	ArtistDelimiters []string `json:"artist_delimiters"`
	SplitIgnore      []string `json:"split_ignore"`
}

func GetUserById(userId int) (User, error) {
	var user User
	var apiKey, apiSecret, spotifyClientId, spotifyClientSecret pgtype.Text
	err := db.Pool.QueryRow(context.Background(),
		`SELECT pk, username, bio, pfp, allow_duplicate_edits, api_key, api_secret, 
			spotify_client_id, spotify_client_secret, settings
		FROM users WHERE pk = $1`,
		userId).Scan(&user.Pk, &user.Username, &user.Bio, &user.Pfp,
		&user.AllowDuplicateEdits, &apiKey, &apiSecret, &spotifyClientId, &spotifyClientSecret, &user.Settings)
	if err != nil {
		return User{}, err
	}

	if apiKey.Status == pgtype.Present {
		user.ApiKey = &apiKey.String
	}
	if apiSecret.Status == pgtype.Present {
		user.ApiSecret = &apiSecret.String
	}
	if spotifyClientId.Status == pgtype.Present {
		user.SpotifyClientId = &spotifyClientId.String
	}
	if spotifyClientSecret.Status == pgtype.Present {
		user.SpotifyClientSecret = &spotifyClientSecret.String
	}

	return user, nil
}

func UpdateUserAPIKey(userId int, apiKey, apiSecret string) error {
	_, err := db.Pool.Exec(context.Background(),
		`UPDATE users SET api_key = $1, api_secret = $2 WHERE pk = $3`,
		apiKey, apiSecret, userId)
	return err
}

func UpdateUserSpotifyCredentials(userId int, clientId, clientSecret string) error {
	_, err := db.Pool.Exec(context.Background(),
		`UPDATE users SET spotify_client_id = $1, spotify_client_secret = $2 WHERE pk = $3`,
		clientId, clientSecret, userId)
	return err
}

func DeleteUserSpotifyCredentials(userId int) error {
	_, err := db.Pool.Exec(context.Background(),
		`UPDATE users SET 
			spotify_client_id = NULL, 
			spotify_client_secret = NULL,
			spotify_access_token = NULL,
			spotify_refresh_token = NULL,
			spotify_token_expires = NULL
		WHERE pk = $1`,
		userId)
	return err
}

// Connected means the user authorized muzi; the access token itself expires hourly and is
// refreshed by the poller using the refresh token
func (u *User) IsSpotifyConnected() bool {
	_, _, _, refreshToken, _, err := GetUserSpotifyCredentials(u.Pk)
	return err == nil && refreshToken != ""
}

// Changes to apply to a batch of plays; nil fields stay as they are
type ScrobbleEdit struct {
	SongName *string `json:"song_name"`
	Artist   *string `json:"artist"`
	Album    *string `json:"album_name"`
}

// Applies an edit to a user's plays and re-links each to its artists, album and song, splitting
// multi-artist credits the same way scrobbling does. Plays that would become identical to an
// existing one (same title, artist and time) are left alone and counted as skipped.
func EditScrobbles(userId int, ids []int, edit ScrobbleEdit) (updated, skipped int, err error) {
	type play struct {
		id                  int
		song, artist, album string
	}
	rows, err := db.Pool.Query(context.Background(),
		`SELECT id, song_name, artist, COALESCE(album_name, '') FROM history
		WHERE user_id = $1 AND id = ANY($2)`,
		userId, ids)
	if err != nil {
		return 0, 0, err
	}
	var plays []play
	for rows.Next() {
		var p play
		if err := rows.Scan(&p.id, &p.song, &p.artist, &p.album); err != nil {
			rows.Close()
			return 0, 0, err
		}
		plays = append(plays, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	// the edit says what the plays are, so rules for plays from scrobblers don't apply
	all, err := db.LoadNames(userId)
	if err != nil {
		return 0, 0, err
	}
	names, albums, songs := all.Artists, all.Albums, all.Songs

	for _, p := range plays {
		if edit.SongName != nil {
			p.song = *edit.SongName
		}
		if edit.Artist != nil {
			p.artist = names.Canonical(*edit.Artist)
		}
		if edit.Album != nil {
			p.album = *edit.Album
		}

		p.song = songs.For(names.Split(p.artist), p.song)
		artistIds, err := getOrCreateArtists(userId, names.Credits(p.artist, p.song))
		if err != nil {
			return updated, skipped, err
		}
		var primaryArtistId *int
		if len(artistIds) > 0 {
			primaryArtistId = &artistIds[0]
		}
		albumId := 0
		if primaryArtistId != nil {
			p.album = albums.Canonical(*primaryArtistId, p.album)
		}
		if p.album != "" && primaryArtistId != nil {
			if albumId, _, err = db.GetOrCreateAlbum(userId, p.album, *primaryArtistId); err != nil {
				return updated, skipped, err
			}
		}
		songArtist := 0
		if primaryArtistId != nil {
			songArtist = *primaryArtistId
		}
		songId, _, err := db.GetOrCreateSong(userId, p.song, songArtist, albumId)
		if err != nil {
			return updated, skipped, err
		}

		_, err = db.Pool.Exec(context.Background(),
			`UPDATE history SET song_name = $1, artist = $2, album_name = $3,
				artist_id = $4, artist_ids = $5, song_id = $6
			WHERE id = $7 AND user_id = $8`,
			p.song, p.artist, p.album, primaryArtistId, artistIds, songId, p.id, userId)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			skipped++
			continue
		}
		if err != nil {
			return updated, skipped, err
		}
		updated++
	}
	return updated, skipped, nil
}
