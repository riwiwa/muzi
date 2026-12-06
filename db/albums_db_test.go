package db

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestMergeAlbums(t *testing.T) {
	useTestDB(t)
	ctx := context.Background()
	var user int
	err := Pool.QueryRow(ctx,
		`INSERT INTO users (username, password) VALUES ('albums_' || md5(random()::text), 'x') RETURNING pk`).Scan(&user)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		Pool.Exec(ctx, "DELETE FROM history WHERE user_id = $1; DELETE FROM users WHERE pk = $1", user)
	})

	artist, _, err := GetOrCreateArtist(user, "xaviersobased")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2024, 10, 1, 12, 0, 0, 0, time.UTC)
	n := 0
	play := func(song, album string) {
		t.Helper()
		n++
		_, err := Pool.Exec(ctx,
			`INSERT INTO history (user_id, timestamp, song_name, artist, album_name, platform, artist_id, artist_ids)
			VALUES ($1, $2, $3, 'xaviersobased', $4, 'test', $5, $6)`,
			user, at.Add(time.Duration(n)*time.Minute), song, album, artist, []int{artist})
		if err != nil {
			t.Fatal(err)
		}
	}
	play("Shared", "Xavier")
	play("Only Upper", "Xavier")
	play("Shared", "xavier")
	play("Shared", "xavier")
	play("Only Lower", "xavier")
	if err := BackfillEntities(); err != nil {
		t.Fatal(err)
	}
	upper, _ := GetAlbumByName(user, "Xavier", artist)
	lower, _ := GetAlbumByName(user, "xavier", artist)
	Pool.Exec(ctx, "UPDATE albums SET cover_url = 'upper.jpg', cover_source = 'spotify' WHERE id = $1", upper.Id)

	if err := RenameAlbum(user, upper.Id, "xavier"); !errors.Is(err, ErrAlbumTitleTaken) {
		t.Fatalf("renaming onto a taken title: %v, want ErrAlbumTitleTaken", err)
	}
	if err := MergeAlbums(user, upper.Id, lower.Id, "xavier"); err != nil {
		t.Fatal(err)
	}

	if _, err := GetAlbumById(upper.Id); err == nil {
		t.Error("the merged album is still there")
	}
	var songs, shared, plays, oldText int
	var cover string
	Pool.QueryRow(ctx, "SELECT count(*) FROM songs WHERE user_id = $1 AND album_id = $2", user, lower.Id).Scan(&songs)
	Pool.QueryRow(ctx, "SELECT count(*) FROM songs WHERE user_id = $1 AND title = 'Shared'", user).Scan(&shared)
	Pool.QueryRow(ctx, "SELECT count(*) FROM history WHERE user_id = $1 AND album_name <> 'xavier'", user).Scan(&oldText)
	Pool.QueryRow(ctx, "SELECT COALESCE(cover_url, '') FROM albums WHERE id = $1", lower.Id).Scan(&cover)
	plays, _ = GetAlbumStats(user, lower.Id)
	if songs != 3 || shared != 1 || plays != 5 || oldText != 0 || cover != "upper.jpg" {
		t.Errorf("kept album has %d songs (%d 'Shared'), %d plays, %d plays with the old title, cover %q; "+
			"want 3 (1), 5, 0, upper.jpg", songs, shared, plays, oldText, cover)
	}

	// the old title still finds the album, for links and for scrobbles
	if a, err := GetAlbumByName(user, "Xavier", artist); err != nil || a.Id != lower.Id {
		t.Errorf("looking up the old title found %d (%v), want %d", a.Id, err, lower.Id)
	}
	if id, created, _ := GetOrCreateAlbum(user, "Xavier", artist); created || id != lower.Id {
		t.Errorf("a scrobble with the old title went to album %d (created: %v), want %d", id, created, lower.Id)
	}
	names, err := LoadAlbumNames(user)
	if err != nil {
		t.Fatal(err)
	}
	if got := names.Canonical(artist, "Xavier"); got != "xavier" {
		t.Errorf("the old title is saved as %q, want xavier", got)
	}

	top, err := GetTopAlbums(user, 10, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(top) != 1 || top[0].AlbumName != "xavier" || top[0].ListenCount != 5 || top[0].Artist != "xaviersobased" {
		t.Errorf("top albums: %+v; want xavier by xaviersobased with 5 plays", top)
	}

	// a later rename keeps every former title
	if err := RenameAlbum(user, lower.Id, "XAVIER"); err != nil {
		t.Fatal(err)
	}
	names, _ = LoadAlbumNames(user)
	if names.Canonical(artist, "Xavier") != "XAVIER" || names.Canonical(artist, "xavier") != "XAVIER" {
		t.Error("former titles don't lead to the renamed album")
	}
}

// An album's heading credits whoever most plays of one of its songs credit, from all its plays
func TestCreditedArtists(t *testing.T) {
	useTestDB(t)
	ctx := context.Background()
	var user int
	err := Pool.QueryRow(ctx,
		`INSERT INTO users (username, password) VALUES ('credits_' || md5(random()::text), 'x') RETURNING pk`).Scan(&user)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		Pool.Exec(ctx, "DELETE FROM history WHERE user_id = $1; DELETE FROM users WHERE pk = $1", user)
	})

	ids := map[string]int{}
	for _, name := range []string{"OsamaSon", "Che", "Amari Middleton"} {
		ids[name], _, _ = GetOrCreateArtist(user, name)
	}
	at := time.Date(2025, 2, 1, 12, 0, 0, 0, time.UTC)
	n := 0
	play := func(song string, credits ...string) {
		t.Helper()
		var artistIds []int
		for _, c := range credits {
			artistIds = append(artistIds, ids[c])
		}
		n++
		_, err := Pool.Exec(ctx,
			`INSERT INTO history (user_id, timestamp, song_name, artist, album_name, platform, artist_id, artist_ids)
			VALUES ($1, $2, $3, 'OsamaSon', 'psykotic', 'test', $4, $5)`,
			user, at.Add(time.Duration(n)*time.Minute), song, artistIds[0], artistIds)
		if err != nil {
			t.Fatal(err)
		}
	}
	play("FMJ (feat. Che)", "OsamaSon", "Che") // the oldest plays, off the album page's first page
	for i := 0; i < 20; i++ {
		play("Habits", "OsamaSon")
	}
	play("Habits", "OsamaSon", "Amari Middleton") // a songwriter one scrobbler lists
	play("HABITS", "OsamaSon", "Amari Middleton") // and in a song saved in another case
	if err := BackfillEntities(); err != nil {
		t.Fatal(err)
	}
	album, _ := GetAlbumByName(user, "psykotic", ids["OsamaSon"])
	songs, err := AlbumSongIds(album.Id)
	if err != nil {
		t.Fatal(err)
	}
	got, err := CreditedArtists(user, ids["OsamaSon"], songs)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"OsamaSon", "Che"}; !slices.Equal(got, want) {
		t.Errorf("the album credits %q, want %q", got, want)
	}
}
