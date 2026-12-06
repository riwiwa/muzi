package web

// ListenBrainz API endpoints for reading a user's listens back, which some ListenBrainz clients
// need before they'll scrobble. Formats follow https://listenbrainz.readthedocs.io (core API and
// JSON docs). As on ListenBrainz they work without a token for public profiles; a private
// profile's need that user's token, or their logged-in session.

import (
	"crypto/md5"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"muzi/db"
	"muzi/scrobble"

	"github.com/go-chi/chi/v5"
)

const (
	listensDefaultCount = 25   // ListenBrainz's DEFAULT_ITEMS_PER_GET
	listensMaxCount     = 1000 // and MAX_ITEMS_PER_GET
)

type lbTrackMetadata struct {
	ArtistName     string         `json:"artist_name"`
	TrackName      string         `json:"track_name"`
	ReleaseName    string         `json:"release_name,omitempty"`
	AdditionalInfo map[string]any `json:"additional_info"`
}

type lbListen struct {
	ListenedAt    int64           `json:"listened_at,omitempty"`
	InsertedAt    int64           `json:"inserted_at,omitempty"`
	PlayingNow    bool            `json:"playing_now,omitempty"`
	RecordingMsid string          `json:"recording_msid,omitempty"`
	UserName      string          `json:"user_name"`
	TrackMetadata lbTrackMetadata `json:"track_metadata"`
}

func lbError(w http.ResponseWriter, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{"code": code, "error": message})
}

func lbPayload(w http.ResponseWriter, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"payload": payload})
}

// The user a read is for, if the request may see them; otherwise it has answered as ListenBrainz
// does for a user that doesn't exist
func lbReadUser(w http.ResponseWriter, r *http.Request) (int, string, bool) {
	username := chi.URLParam(r, "username")
	userId, err := getUserIdByUsername(r.Context(), username)
	if err == nil && !canViewProfile(r, userId) {
		token := strings.TrimSpace(r.Header.Get("Authorization"))
		for _, prefix := range []string{"Token ", "Bearer "} {
			token = strings.TrimPrefix(token, prefix)
		}
		if tokenUser, _, tokenErr := scrobble.GetUserByAPIKey(token); tokenErr != nil || tokenUser != userId {
			err = fmt.Errorf("private profile")
		}
	}
	if err != nil {
		lbError(w, http.StatusNotFound, "Cannot find user: "+username)
		return 0, "", false
	}
	return userId, username, true
}

// A stable id for a recording as scrobbled (artist and title), in the UUID form of
// ListenBrainz's recording_msid
func recordingMsid(artist, title string) string {
	h := md5.Sum([]byte(strings.ToLower(artist) + "\x00" + strings.ToLower(title)))
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[0:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

func optionalTimestamp(q string) (*int64, error) {
	if q == "" {
		return nil, nil
	}
	ts, err := strconv.ParseInt(q, 10, 64)
	if err != nil || ts < 0 {
		return nil, fmt.Errorf("invalid timestamp")
	}
	return &ts, nil
}

// GET /1/user/{username}/listens?count=&min_ts=&max_ts=
func lbListensHandler(w http.ResponseWriter, r *http.Request) {
	userId, username, ok := lbReadUser(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	count := listensDefaultCount
	if c := q.Get("count"); c != "" {
		n, err := strconv.Atoi(c)
		if err != nil || n < 0 {
			lbError(w, http.StatusBadRequest, "count should be a non-negative number")
			return
		}
		count = min(n, listensMaxCount)
	}
	minTs, err := optionalTimestamp(q.Get("min_ts"))
	if err != nil {
		lbError(w, http.StatusBadRequest, "min_ts should be a Unix timestamp")
		return
	}
	maxTs, err := optionalTimestamp(q.Get("max_ts"))
	if err != nil {
		lbError(w, http.StatusBadRequest, "max_ts should be a Unix timestamp")
		return
	}
	if minTs != nil && maxTs != nil {
		lbError(w, http.StatusBadRequest, "You may only specify max_ts or min_ts, not both.")
		return
	}

	listens, err := db.GetListens(userId, count, minTs, maxTs)
	if err != nil {
		lbError(w, http.StatusInternalServerError, "Could not get listens")
		return
	}
	_, latest, oldest, err := db.GetListenSummary(userId)
	if err != nil {
		lbError(w, http.StatusInternalServerError, "Could not get listens")
		return
	}
	out := make([]lbListen, 0, len(listens))
	for _, l := range listens {
		out = append(out, lbListen{
			ListenedAt:    l.Timestamp.Unix(),
			InsertedAt:    l.Timestamp.Unix(),
			RecordingMsid: recordingMsid(l.Artist, l.Title),
			UserName:      username,
			TrackMetadata: lbTrackMetadata{
				ArtistName:     l.Artist,
				TrackName:      l.Title,
				ReleaseName:    l.Album,
				AdditionalInfo: map[string]any{},
			},
		})
	}
	payload := map[string]any{"count": len(out), "user_id": username, "listens": out}
	payload["latest_listen_ts"], payload["oldest_listen_ts"] = int64(0), int64(0)
	if !latest.IsZero() {
		payload["latest_listen_ts"], payload["oldest_listen_ts"] = latest.Unix(), oldest.Unix()
	}
	lbPayload(w, payload)
}

// GET /1/user/{username}/playing-now: at most one listen, without listened_at
func lbPlayingNowHandler(w http.ResponseWriter, r *http.Request) {
	userId, username, ok := lbReadUser(w, r)
	if !ok {
		return
	}
	listens := []lbListen{}
	if np, ok := scrobble.GetNowPlaying(userId); ok {
		info := map[string]any{}
		if np.MsPlayed > 0 {
			info["duration_ms"] = np.MsPlayed
		}
		listens = append(listens, lbListen{
			PlayingNow: true,
			UserName:   username,
			TrackMetadata: lbTrackMetadata{
				ArtistName:     np.Artist,
				TrackName:      np.SongName,
				ReleaseName:    np.Album,
				AdditionalInfo: info,
			},
		})
	}
	lbPayload(w, map[string]any{"count": len(listens), "user_id": username, "playing_now": true, "listens": listens})
}

// GET /1/user/{username}/listen-count
func lbListenCountHandler(w http.ResponseWriter, r *http.Request) {
	userId, _, ok := lbReadUser(w, r)
	if !ok {
		return
	}
	count, _, _, err := db.GetListenSummary(userId)
	if err != nil {
		lbError(w, http.StatusInternalServerError, "Could not count listens")
		return
	}
	lbPayload(w, map[string]any{"count": count})
}
