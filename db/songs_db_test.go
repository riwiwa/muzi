package db

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestMergeSongs(t *testing.T) {
	useTestDB(t)
	ctx := context.Background()
	var user int
	err := Pool.QueryRow(ctx,
		`INSERT INTO users (username, password) VALUES ('songs_' || md5(random()::text), 'x') RETURNING pk`).Scan(&user)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		Pool.Exec(ctx, "DELETE FROM history WHERE user_id = $1; DELETE FROM users WHERE pk = $1", user)
	})

	artist, _, err := GetOrCreateArtist(user, "Beyoncé")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2024, 11, 1, 12, 0, 0, 0, time.UTC)
	play := func(song string, minute, msPlayed int) {
		t.Helper()
		_, err := Pool.Exec(ctx,
			`INSERT INTO history (user_id, timestamp, song_name, artist, album_name, platform, artist_id, artist_ids, ms_played)
			VALUES ($1, $2, $3, 'Beyoncé', 'I Am', 'test', $4, $5, $6)`,
			user, at.Add(time.Duration(minute)*time.Minute), song, artist, []int{artist}, msPlayed)
		if err != nil {
			t.Fatal(err)
		}
	}
	play("Halo", 1, 0)
	play("Halo", 2, 200000)
	play("halo", 1, 200000) // the same listen as the first, saved under the other spelling
	play("halo", 3, 200000)
	if err := BackfillEntities(); err != nil {
		t.Fatal(err)
	}
	album, _ := GetAlbumByName(user, "I Am", artist)
	upper, _ := GetSongByKey(user, "Halo", artist, album.Id)
	lower, _ := GetSongByKey(user, "halo", artist, album.Id)

	if _, err := RenameSong(user, upper.Id, "halo", AbortOnDuplicates); !errors.Is(err, ErrSongTitleTaken) {
		t.Fatalf("renaming onto a taken title: %v, want ErrSongTitleTaken", err)
	}
	// counting, or stopping at duplicates, changes nothing
	for _, dup := range []DuplicatePlays{CountDuplicates, AbortOnDuplicates} {
		n, err := MergeSongs(user, upper.Id, lower.Id, "halo", dup)
		if n != 1 || (dup == AbortOnDuplicates) != errors.Is(err, ErrDuplicatePlays) {
			t.Errorf("merge with %v: %d duplicates, %v", dup, n, err)
		}
		if _, err := GetSongById(upper.Id); err != nil {
			t.Fatalf("merge with %v changed things: %v", dup, err)
		}
	}
	removed, err := MergeSongs(user, upper.Id, lower.Id, "halo", RemoveDuplicates)
	if err != nil || removed != 1 {
		t.Fatalf("merge: removed %d, %v; want 1", removed, err)
	}

	if _, err := GetSongById(upper.Id); err == nil {
		t.Error("the merged song is still there")
	}
	var plays, oldText, kept int
	plays, _ = GetSongStats(user, lower.Id)
	Pool.QueryRow(ctx, "SELECT count(*) FROM history WHERE user_id = $1 AND song_name <> 'halo'", user).Scan(&oldText)
	Pool.QueryRow(ctx, "SELECT ms_played FROM history WHERE user_id = $1 AND timestamp = $2", user, at.Add(time.Minute)).Scan(&kept)
	if plays != 3 || oldText != 0 || kept != 200000 {
		t.Errorf("kept song has %d plays, %d still read the old title, the listen saved twice kept %d ms; "+
			"want 3, 0, 200000", plays, oldText, kept)
	}

	// the old title leads to the song, for scrobbles and links
	names, err := LoadSongNames(user)
	if err != nil {
		t.Fatal(err)
	}
	if got := names.Canonical("Beyoncé", "Halo"); got != "halo" {
		t.Errorf("the old title is saved as %q, want halo", got)
	}
	if id, created, _ := GetOrCreateSong(user, "Halo", artist, album.Id); created || id != lower.Id {
		t.Errorf("a play with the old title went to song %d (created: %v), want %d", id, created, lower.Id)
	}
	if songs, err := GetSongsByName(user, "Halo", artist); err != nil || len(songs) != 1 || songs[0].Id != lower.Id {
		t.Errorf("the song page for the old title finds %+v (%v)", songs, err)
	}

	// a later rename keeps every former title leading to it
	if _, err := RenameSong(user, lower.Id, "HALO", AbortOnDuplicates); err != nil {
		t.Fatal(err)
	}
	names, _ = LoadSongNames(user)
	if names.Canonical("Beyoncé", "Halo") != "HALO" || names.Canonical("Beyoncé", "halo") != "HALO" {
		t.Error("former titles don't lead to the renamed song")
	}
}
