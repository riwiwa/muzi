package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"muzi/db"
	"muzi/internal/dbtest"
	"muzi/scrobble"

	"github.com/go-chi/chi/v5"
)

type lbResponse struct {
	Payload struct {
		Count          int        `json:"count"`
		UserId         string     `json:"user_id"`
		PlayingNow     bool       `json:"playing_now"`
		LatestListenTs int64      `json:"latest_listen_ts"`
		OldestListenTs int64      `json:"oldest_listen_ts"`
		Listens        []lbListen `json:"listens"`
	} `json:"payload"`
	Code  int    `json:"code"`
	Error string `json:"error"`
}

func lbGet(t *testing.T, path, token string) (int, lbResponse) {
	t.Helper()
	r := chi.NewRouter()
	r.Get("/1/user/{username}/listens", lbListensHandler)
	r.Get("/1/user/{username}/playing-now", lbPlayingNowHandler)
	r.Get("/1/user/{username}/listen-count", lbListenCountHandler)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Token "+token)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var res lbResponse
	if err := json.NewDecoder(w.Body).Decode(&res); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return w.Code, res
}

func TestListenBrainzReads(t *testing.T) {
	dbtest.Setup(t)
	ctx := context.Background()
	user, name := dbtest.CreateUser(t)
	other, _ := dbtest.CreateUser(t)
	db.Pool.Exec(ctx, "UPDATE users SET public_profile = true WHERE pk = $1", user)

	// 30 plays a minute apart, half a second past the minute, so whole-second bounds matter
	base := int64(1700000000)
	for i := 0; i < 30; i++ {
		at := time.Unix(base+int64(i)*60, 500_000_000)
		_, err := db.Pool.Exec(ctx,
			`INSERT INTO history (user_id, timestamp, song_name, artist, album_name, platform)
			VALUES ($1, $2, $3, 'Bladee', 'Eversince', 'test')`,
			user, at, fmt.Sprintf("Song %d", i))
		if err != nil {
			t.Fatal(err)
		}
	}
	ts := func(i int) int64 { return base + int64(i)*60 }
	listened := func(res lbResponse) []int64 {
		var out []int64
		for _, l := range res.Payload.Listens {
			out = append(out, l.ListenedAt)
		}
		return out
	}

	code, res := lbGet(t, "/1/user/"+name+"/listens", "")
	if code != 200 || res.Payload.Count != 25 || res.Payload.UserId != name || listened(res)[0] != ts(29) ||
		listened(res)[24] != ts(5) || res.Payload.LatestListenTs != ts(29) || res.Payload.OldestListenTs != ts(0) {
		t.Fatalf("default listens: %d, %+v", code, res.Payload)
	}
	first := res.Payload.Listens[0]
	if first.TrackMetadata.ArtistName != "Bladee" || first.TrackMetadata.ReleaseName != "Eversince" ||
		first.RecordingMsid == "" || first.UserName != name || first.PlayingNow {
		t.Errorf("a listen reads %+v", first)
	}

	// paging back with max_ts from the oldest seen, and forward with min_ts from the newest, is
	// exclusive in whole seconds: nothing repeats or is skipped
	_, res = lbGet(t, "/1/user/"+name+"/listens?count=10&max_ts="+strconv.FormatInt(ts(5), 10), "")
	if got := listened(res); len(got) != 5 || got[0] != ts(4) || got[4] != ts(0) {
		t.Errorf("max_ts: %v", got)
	}
	_, res = lbGet(t, "/1/user/"+name+"/listens?count=3&min_ts="+strconv.FormatInt(ts(10), 10), "")
	if got := listened(res); len(got) != 3 || got[0] != ts(13) || got[2] != ts(11) {
		t.Errorf("min_ts gives the earliest after it, newest first: %v", got)
	}
	_, res = lbGet(t, "/1/user/"+name+"/listens?count=5000", "")
	if res.Payload.Count != 30 {
		t.Errorf("a big count gave %d listens", res.Payload.Count)
	}
	for _, q := range []string{"min_ts=1&max_ts=2", "count=-1", "count=x", "max_ts=soon"} {
		if code, res := lbGet(t, "/1/user/"+name+"/listens?"+q, ""); code != 400 || res.Code != 400 || res.Error == "" {
			t.Errorf("%s: %d %+v, want a 400 error", q, code, res)
		}
	}
	if code, _ := lbGet(t, "/1/user/nobody_at_all/listens", ""); code != 404 {
		t.Errorf("an unknown user: %d", code)
	}
	if _, res := lbGet(t, "/1/user/"+name+"/listen-count", ""); res.Payload.Count != 30 {
		t.Errorf("listen-count: %d", res.Payload.Count)
	}

	// a private profile answers only its own token
	db.Pool.Exec(ctx, "UPDATE users SET public_profile = false, api_key = 'own-key' WHERE pk = $1", user)
	db.Pool.Exec(ctx, "UPDATE users SET api_key = 'other-key' WHERE pk = $1", other)
	for token, want := range map[string]int{"": 404, "other-key": 404, "own-key": 200} {
		if code, _ := lbGet(t, "/1/user/"+name+"/listen-count", token); code != want {
			t.Errorf("private profile with token %q: %d, want %d", token, code, want)
		}
	}

	// now playing: one listen without listened_at, until the track would have ended
	_, res = lbGet(t, "/1/user/"+name+"/playing-now", "own-key")
	if res.Payload.Count != 0 || !res.Payload.PlayingNow || res.Payload.Listens == nil {
		t.Errorf("nothing playing: %+v", res.Payload)
	}
	scrobble.UpdateNowPlaying(scrobble.NowPlaying{UserId: user, SongName: "Obedient", Artist: "Bladee",
		MsPlayed: 180000, Platform: "listenbrainz", UpdatedAt: time.Now()})
	_, res = lbGet(t, "/1/user/"+name+"/playing-now", "own-key")
	if res.Payload.Count != 1 || res.Payload.Listens[0].ListenedAt != 0 || !res.Payload.Listens[0].PlayingNow ||
		res.Payload.Listens[0].TrackMetadata.TrackName != "Obedient" {
		t.Errorf("playing: %+v", res.Payload)
	}
	scrobble.UpdateNowPlaying(scrobble.NowPlaying{UserId: user, SongName: "Obedient", Artist: "Bladee",
		MsPlayed: 180000, Platform: "listenbrainz", UpdatedAt: time.Now().Add(-4 * time.Minute)})
	if _, res = lbGet(t, "/1/user/"+name+"/playing-now", "own-key"); res.Payload.Count != 0 {
		t.Errorf("a track that would have ended is still playing: %+v", res.Payload)
	}
}
