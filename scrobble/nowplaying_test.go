package scrobble

import (
	"sync"
	"testing"
	"time"
)

// Handlers and the Spotify poller use now-playing at once; run with -race to check it's guarded
func TestNowPlayingConcurrently(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				UpdateNowPlaying(NowPlaying{UserId: 1000 + j%3, SongName: "x", Platform: "spotify", UpdatedAt: time.Now()})
				GetNowPlaying(1000 + j%3)
				if j%50 == 0 {
					ClearNowPlayingPlatform(1000+j%3, "spotify")
					ClearNowPlaying(1000 + j%3)
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestNowPlayingExpires(t *testing.T) {
	UpdateNowPlaying(NowPlaying{UserId: 2000, SongName: "short", MsPlayed: 1000, Platform: "lastfm_api",
		UpdatedAt: time.Now().Add(-2 * time.Second)})
	UpdateNowPlaying(NowPlaying{UserId: 2000, SongName: "unknown length", Platform: "listenbrainz",
		UpdatedAt: time.Now().Add(-5 * time.Minute)})
	np, ok := GetNowPlaying(2000)
	if !ok || np.SongName != "unknown length" {
		t.Errorf("got %+v, %v; want the track of unknown length, which counts for 10 minutes", np, ok)
	}
	UpdateNowPlaying(NowPlaying{UserId: 2000, SongName: "unknown length", Platform: "listenbrainz",
		UpdatedAt: time.Now().Add(-11 * time.Minute)})
	if np, ok := GetNowPlaying(2000); ok {
		t.Errorf("an hour-old track is still playing: %+v", np)
	}
}
