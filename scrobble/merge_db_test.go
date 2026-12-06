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
		{SongName: "Halo", Artist: "Beyonce", Album: "I Am", Timestamp: at(1)},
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

	if _, err := db.RenameArtist(user, from.Id, "Beyoncé"); !errors.Is(err, db.ErrArtistNameTaken) {
		t.Fatalf("renaming onto an existing name: got %v, want ErrArtistNameTaken", err)
	}
	foreign, _, _ := db.GetOrCreateArtist(other, "Someone")
	if _, err := db.MergeArtists(user, foreign, to.Id, "Beyoncé"); !errors.Is(err, db.ErrArtistNotFound) {
		t.Fatalf("merging another user's artist: got %v, want ErrArtistNotFound", err)
	}

	skipped, err := db.MergeArtists(user, from.Id, to.Id, "Beyoncé")
	if err != nil {
		t.Fatal(err)
	}
	if skipped != 1 {
		t.Errorf("skipped %d plays, want 1", skipped)
	}
	if _, err := db.GetArtistById(from.Id); err == nil {
		t.Error("merged artist still exists")
	}
	if plays, _ := db.GetArtistStats(user, to.Id); plays != 5 {
		t.Errorf("kept artist has %d plays, want 5", plays)
	}

	var albums, songs, halos int
	db.Pool.QueryRow(ctx, "SELECT count(*) FROM albums WHERE user_id = $1 AND title = 'I Am'", user).Scan(&albums)
	db.Pool.QueryRow(ctx, "SELECT count(*) FROM songs WHERE user_id = $1 AND title = 'Halo'", user).Scan(&songs)
	db.Pool.QueryRow(ctx,
		`SELECT count(*) FROM history h JOIN songs s ON s.id = h.song_id
		WHERE h.user_id = $1 AND s.title = 'Halo' AND s.artist_id = $2`, user, to.Id).Scan(&halos)
	if albums != 1 || songs != 1 || halos != 3 {
		t.Errorf("got %d 'I Am' albums, %d 'Halo' songs, %d plays linked to it; want 1, 1, 3", albums, songs, halos)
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
	if _, err := db.RenameArtist(user, to.Id, "Queen B"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Beyonce", "Beyoncé"} {
		if id, created, _ := db.GetOrCreateArtist(user, name); created || id != to.Id {
			t.Errorf("%q resolved to artist %d (created: %v), want %d", name, id, created, to.Id)
		}
	}
}
