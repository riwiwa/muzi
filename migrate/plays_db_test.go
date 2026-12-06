package migrate

import (
	"context"
	"slices"
	"testing"
	"time"

	"muzi/db"
	"muzi/internal/dbtest"
)

func countPlays(t *testing.T, userId int) int {
	t.Helper()
	var n int
	db.Pool.QueryRow(context.Background(), "SELECT count(*) FROM history WHERE user_id = $1", userId).Scan(&n)
	return n
}

func TestInsertPlays(t *testing.T) {
	dbtest.Setup(t)
	user, _ := dbtest.CreateUser(t)
	other, _ := dbtest.CreateUser(t)
	at := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)

	plays := []Play{
		{UserId: user, Timestamp: at, SongName: "Song A", Artist: "Artist X, Artist Y", Album: "Album", MsPlayed: 180000},
		{UserId: user, Timestamp: at.Add(10 * time.Minute), SongName: "Song B", Artist: "Artist X"},
	}
	if n, err := insertPlays(plays, "test", 0); err != nil || n != 2 {
		t.Fatalf("first insert: %d, %v; want 2", n, err)
	}
	if n, err := insertPlays(plays, "test", 0); err != nil || n != 0 {
		t.Errorf("re-inserting the same plays added %d (%v), want 0", n, err)
	}

	var artists int
	db.Pool.QueryRow(context.Background(),
		"SELECT cardinality(artist_ids) FROM history WHERE user_id = $1 AND song_name = 'Song A'", user).Scan(&artists)
	if artists != 2 {
		t.Errorf("a two-artist credit got %d artist ids, want 2", artists)
	}

	// the same song two minutes later, with different capitalization, as another source might log it
	near := []Play{{UserId: user, Timestamp: at.Add(2 * time.Minute), SongName: "song a", Artist: "artist x, artist y"}}
	if n, _ := insertPlays(near, "test", 5*time.Minute); n != 0 {
		t.Errorf("a play within the near-duplicate window was added")
	}
	// another user's history doesn't count as a duplicate
	near[0].UserId = other
	if n, _ := insertPlays(near, "test", 5*time.Minute); n != 1 {
		t.Errorf("another user's play was treated as a duplicate")
	}
	// without a window it's a separate play
	near[0].UserId = user
	if n, _ := insertPlays(near, "test", 0); n != 1 {
		t.Errorf("without a near-duplicate window the play should be added")
	}
	if got := countPlays(t, user); got != 3 {
		t.Errorf("user has %d plays, want 3", got)
	}
}

// After artists are merged, re-importing plays that use a merged-away name finds them as
// duplicates instead of adding them again
func TestReimportAfterMerge(t *testing.T) {
	dbtest.Setup(t)
	user, _ := dbtest.CreateUser(t)
	at := time.Date(2024, 5, 1, 12, 0, 0, 0, time.UTC)
	plays := []Play{
		{UserId: user, Timestamp: at, SongName: "Halo", Artist: "Beyonce"},
		{UserId: user, Timestamp: at.Add(time.Hour), SongName: "Crazy", Artist: "Beyonce, Jay-Z"},
		{UserId: user, Timestamp: at.Add(2 * time.Hour), SongName: "Drunk", Artist: "Jay-Z,Beyonce"},
		{UserId: user, Timestamp: at.Add(3 * time.Hour), SongName: "Halo", Artist: "Beyoncé"},
	}
	if n, err := insertPlays(plays, "lastfm", 0); err != nil || n != 4 {
		t.Fatalf("first import: %d, %v; want 4", n, err)
	}
	tracks := []SpotifyTrack{
		{Timestamp: at.Add(4 * time.Hour), Played: 60000, Name: "Halo", Artist: "Beyonce"},
		{Timestamp: at.Add(5 * time.Hour), Played: 60000, Name: "Crazy", Artist: "Beyonce"},
	}
	ImportSpotify(slices.Clone(tracks), user, nil)
	if n := countPlays(t, user); n != 6 {
		t.Fatalf("%d plays after the Spotify import, want 6", n)
	}

	from, _ := db.GetArtistByName(user, "Beyonce")
	to, _ := db.GetArtistByName(user, "Beyoncé")
	if _, err := db.MergeArtists(user, from.Id, to.Id, "Beyoncé", db.RemoveDuplicates); err != nil {
		t.Fatal(err)
	}

	// plays saved before the merge read the same as plays saved after it
	names, err := db.LoadArtistNames(user)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range plays {
		var got string
		db.Pool.QueryRow(context.Background(),
			"SELECT artist FROM history WHERE user_id = $1 AND timestamp = $2", user, p.Timestamp).Scan(&got)
		if want := names.Canonical(p.Artist); got != want {
			t.Errorf("play by %q was renamed to %q, but new plays would be saved as %q", p.Artist, got, want)
		}
	}

	if n, err := insertPlays(slices.Clone(plays), "lastfm", 0); err != nil || n != 0 {
		t.Errorf("re-importing after the merge added %d plays (%v), want 0", n, err)
	}
	ImportSpotify(slices.Clone(tracks), user, nil)
	if n := countPlays(t, user); n != 6 {
		t.Errorf("%d plays after re-importing, want 6", n)
	}

	// a new play under the old name is saved under the current one
	newPlay := []Play{{UserId: user, Timestamp: at.Add(24 * time.Hour), SongName: "Halo", Artist: "Beyonce, Jay-Z"}}
	if n, err := insertPlays(newPlay, "lastfm", 0); err != nil || n != 1 {
		t.Fatalf("new play: %d, %v; want 1", n, err)
	}
	var artist string
	db.Pool.QueryRow(context.Background(),
		"SELECT artist FROM history WHERE user_id = $1 AND timestamp = $2", user, newPlay[0].Timestamp).Scan(&artist)
	if artist != "Beyoncé, Jay-Z" {
		t.Errorf("new play was saved as %q, want %q", artist, "Beyoncé, Jay-Z")
	}
}

// The Spotify export names one artist per play, so a comma in it doesn't split it
func TestSpotifyImportKeepsCommaNames(t *testing.T) {
	dbtest.Setup(t)
	user, _ := dbtest.CreateUser(t)
	at := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	ImportSpotify([]SpotifyTrack{{Timestamp: at, Played: 60000, Name: "EARFQUAKE", Artist: "Tyler, The Creator"}}, user, nil)

	var names []string
	db.Pool.QueryRow(context.Background(),
		`SELECT array_agg(a.name) FROM history h JOIN artists a ON a.id = ANY(h.artist_ids)
		WHERE h.user_id = $1`, user).Scan(&names)
	if !slices.Equal(names, []string{"Tyler, The Creator"}) {
		t.Errorf("imported play credited %q, want one artist", names)
	}
}
