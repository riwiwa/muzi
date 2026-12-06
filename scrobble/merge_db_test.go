package scrobble

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"muzi/db"
	"muzi/internal/dbtest"
)

func TestMergeArtists(t *testing.T) {
	dbtest.Setup(t)
	user, _ := dbtest.CreateUser(t)
	other, _ := dbtest.CreateUser(t)
	ctx := context.Background()
	at := func(h int) time.Time { return time.Date(2024, 4, 1, h, 0, 0, 0, time.UTC) }
	for _, s := range []Scrobble{
		{SongName: "Halo", Artist: "Beyonce", Album: "I Am", Timestamp: at(1), MsPlayed: 200000},
		{SongName: "Crazy", Artist: "Beyonce, Jay-Z", Album: "Dangerously", Timestamp: at(2)},
		{SongName: "Halo", Artist: "Beyoncé", Album: "I Am", Timestamp: at(3)},
		// the same play imported under both spellings can't share one name afterwards
		{SongName: "Halo", Artist: "Beyoncé", Album: "I Am", Timestamp: at(1)},
		{SongName: "Duet", Artist: "Beyoncé, Beyonce", Timestamp: at(4)},
	} {
		s.UserId, s.Platform = user, "test"
		if err := SaveScrobble(s); err != nil {
			t.Fatal(err)
		}
	}
	from, _ := db.GetArtistByName(user, "Beyonce")
	to, _ := db.GetArtistByName(user, "Beyoncé")

	if _, err := db.RenameArtist(user, from.Id, "Beyoncé", db.AbortOnDuplicates); !errors.Is(err, db.ErrArtistNameTaken) {
		t.Fatalf("renaming onto an existing name: got %v, want ErrArtistNameTaken", err)
	}
	foreign, _, _ := db.GetOrCreateArtist(other, "Someone")
	if _, err := db.MergeArtists(user, foreign, to.Id, "Beyoncé", db.RemoveDuplicates); !errors.Is(err, db.ErrArtistNotFound) {
		t.Fatalf("merging another user's artist: got %v, want ErrArtistNotFound", err)
	}

	// counting, or stopping at duplicates, changes nothing
	for _, dup := range []db.DuplicatePlays{db.CountDuplicates, db.AbortOnDuplicates} {
		n, err := db.MergeArtists(user, from.Id, to.Id, "Beyoncé", dup)
		if n != 1 || (dup == db.AbortOnDuplicates) != errors.Is(err, db.ErrDuplicatePlays) {
			t.Errorf("merge with %v: %d duplicates, %v", dup, n, err)
		}
		if _, err := db.GetArtistById(from.Id); err != nil {
			t.Fatalf("merge with %v changed things: %v", dup, err)
		}
	}

	removed, err := db.MergeArtists(user, from.Id, to.Id, "Beyoncé", db.RemoveDuplicates)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Errorf("removed %d plays, want 1", removed)
	}
	// of the listen saved under both names, the copy with a play length stays
	var kept int
	db.Pool.QueryRow(ctx, "SELECT ms_played FROM history WHERE user_id = $1 AND timestamp = $2", user, at(1)).Scan(&kept)
	if kept != 200000 {
		t.Errorf("kept the copy with ms_played %d, want 200000", kept)
	}
	if _, err := db.GetArtistById(from.Id); err == nil {
		t.Error("merged artist still exists")
	}
	if plays, _ := db.GetArtistStats(user, to.Id); plays != 4 {
		t.Errorf("kept artist has %d plays, want 4", plays)
	}

	var albums, songs, halos int
	db.Pool.QueryRow(ctx, "SELECT count(*) FROM albums WHERE user_id = $1 AND title = 'I Am'", user).Scan(&albums)
	db.Pool.QueryRow(ctx, "SELECT count(*) FROM songs WHERE user_id = $1 AND title = 'Halo'", user).Scan(&songs)
	db.Pool.QueryRow(ctx,
		`SELECT count(*) FROM history h JOIN songs s ON s.id = h.song_id
		WHERE h.user_id = $1 AND s.title = 'Halo' AND s.artist_id = $2`, user, to.Id).Scan(&halos)
	if albums != 1 || songs != 1 || halos != 2 {
		t.Errorf("got %d 'I Am' albums, %d 'Halo' songs, %d plays linked to it; want 1, 1, 2", albums, songs, halos)
	}

	var duet []int
	db.Pool.QueryRow(ctx, "SELECT artist_ids FROM history WHERE user_id = $1 AND song_name = 'Duet'", user).Scan(&duet)
	if !slices.Equal(duet, []int{to.Id}) {
		t.Errorf("a play credited to both artists has artist_ids %v, want [%d]", duet, to.Id)
	}

	// listens still scrobbled under the old name, and links to it, find the kept artist
	if err := SaveScrobble(Scrobble{UserId: user, SongName: "Halo", Artist: "Beyonce", Album: "I Am",
		Timestamp: at(5), Platform: "test"}); err != nil {
		t.Fatal(err)
	}
	var artistId int
	var artistText string
	db.Pool.QueryRow(ctx, "SELECT artist_id, artist FROM history WHERE user_id = $1 AND timestamp = $2",
		user, at(5)).Scan(&artistId, &artistText)
	if artistId != to.Id || artistText != "Beyoncé" {
		t.Errorf("new scrobble under the old name went to artist %d as %q, want %d as %q",
			artistId, artistText, to.Id, "Beyoncé")
	}
	// a client re-sending a play from before the merge doesn't add it again
	err = SaveScrobble(Scrobble{UserId: user, SongName: "Crazy", Artist: "Beyonce, Jay-Z", Timestamp: at(2), Platform: "test"})
	if err == nil || err.Error() != "duplicate scrobble" {
		t.Errorf("re-sending a play under the old name: got %v, want a duplicate", err)
	}
	if a, err := db.GetArtistByName(user, "Beyonce"); err != nil || a.Id != to.Id {
		t.Errorf("looking up the old name found artist %d (%v), want %d", a.Id, err, to.Id)
	}

	// a later rename keeps every former name pointing at the artist
	if _, err := db.RenameArtist(user, to.Id, "Queen B", db.AbortOnDuplicates); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Beyonce", "Beyoncé"} {
		if id, created, _ := db.GetOrCreateArtist(user, name); created || id != to.Id {
			t.Errorf("%q resolved to artist %d (created: %v), want %d", name, id, created, to.Id)
		}
	}
}

// Names with a comma stay one artist when the source names a single artist, and from then on
// in lists too
func TestCommaArtistNames(t *testing.T) {
	dbtest.Setup(t)
	user, _ := dbtest.CreateUser(t)
	at := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	credits := func(ts time.Time) []string {
		var names []string
		db.Pool.QueryRow(context.Background(),
			`SELECT array_agg(a.name ORDER BY i) FROM history h, unnest(h.artist_ids) WITH ORDINALITY u(id, i)
			JOIN artists a ON a.id = u.id WHERE h.user_id = $1 AND h.timestamp = $2`, user, ts).Scan(&names)
		return names
	}

	err := SaveScrobble(Scrobble{UserId: user, SongName: "EARFQUAKE", Artist: "Tyler, The Creator",
		Timestamp: at, Platform: "spotify", SingleArtist: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := credits(at); !slices.Equal(got, []string{"Tyler, The Creator"}) {
		t.Errorf("single-artist scrobble credited %q", got)
	}
	err = SaveScrobble(Scrobble{UserId: user, SongName: "SEE YOU AGAIN", Artist: "Tyler,The Creator, Kali Uchis",
		Timestamp: at.Add(time.Hour), Platform: "listenbrainz"})
	if err != nil {
		t.Fatal(err)
	}
	if got := credits(at.Add(time.Hour)); !slices.Equal(got, []string{"Tyler, The Creator", "Kali Uchis"}) {
		t.Errorf("list naming a known comma name credited %q", got)
	}
	err = SaveScrobble(Scrobble{UserId: user, SongName: "Song", Artist: "Sematary, Ghost Mountain",
		Timestamp: at.Add(2 * time.Hour), Platform: "listenbrainz"})
	if err != nil {
		t.Fatal(err)
	}
	if got := credits(at.Add(2 * time.Hour)); !slices.Equal(got, []string{"Sematary", "Ghost Mountain"}) {
		t.Errorf("plain list credited %q", got)
	}
}

// After a song is renamed, a scrobble re-sent with its old title is the same play, not a new one
func TestRenamedSongCatchesResentScrobbles(t *testing.T) {
	dbtest.Setup(t)
	user, _ := dbtest.CreateUser(t)
	at := time.Date(2024, 12, 1, 12, 0, 0, 0, time.UTC)
	s := Scrobble{UserId: user, SongName: "seen a lot of things", Artist: "xaviersobased", Album: "Xavier",
		Timestamp: at, Platform: "listenbrainz"}
	if err := SaveScrobble(s); err != nil {
		t.Fatal(err)
	}
	var songId int
	db.Pool.QueryRow(context.Background(), "SELECT song_id FROM history WHERE user_id = $1", user).Scan(&songId)
	if _, err := db.RenameSong(user, songId, "Seen A Lot Of Things", db.AbortOnDuplicates); err != nil {
		t.Fatal(err)
	}
	if err := SaveScrobble(s); err == nil || err.Error() != "duplicate scrobble" {
		t.Errorf("re-sending the play with the old title: %v, want a duplicate", err)
	}
	s.Timestamp = at.Add(time.Hour)
	if err := SaveScrobble(s); err != nil {
		t.Fatal(err)
	}
	var titles []string
	db.Pool.QueryRow(context.Background(),
		"SELECT array_agg(DISTINCT song_name) FROM history WHERE user_id = $1", user).Scan(&titles)
	if !slices.Equal(titles, []string{"Seen A Lot Of Things"}) {
		t.Errorf("plays read %q, want only the new title", titles)
	}
}
