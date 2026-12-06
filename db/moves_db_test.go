package db

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// Spotify credits leaks to the account that uploaded them; the user files them under the artists
func TestMoveSongAndAlbum(t *testing.T) {
	useTestDB(t)
	ctx := context.Background()
	var user int
	err := Pool.QueryRow(ctx,
		`INSERT INTO users (username, password) VALUES ('moves_' || md5(random()::text), 'x') RETURNING pk`).Scan(&user)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		Pool.Exec(ctx, "DELETE FROM history WHERE user_id = $1; DELETE FROM users WHERE pk = $1", user)
	})

	at := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	play := func(platform, song, text, album string, minute int, credits ...string) {
		t.Helper()
		var ids []int
		for _, c := range credits {
			id, _, err := GetOrCreateArtist(user, c)
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		_, err := Pool.Exec(ctx,
			`INSERT INTO history (user_id, timestamp, song_name, artist, album_name, platform, artist_id, artist_ids, ms_played)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1000)`,
			user, at.Add(time.Duration(minute)*time.Minute), song, text, album, platform, ids[0], ids)
		if err != nil {
			t.Fatal(err)
		}
	}
	dga := "Drain Gang Archive"
	play("spotify", "BLEACH", dga, "Bleach", 1, dga)
	play("spotify", "BLEACH", dga, "Bleach", 2, dga)
	play("spotify", "Bleach", dga, "Bleach", 3, dga)
	play("lastfm", "BLEACH", "Bladee, Ecco2k", "BLEACH", 1, "Bladee", "Ecco2k") // the same listen as minute 1
	play("listenbrainz", "BLEACH", "Bladee, Ecco2k", "BLEACH", 4, "Bladee", "Ecco2k")
	play("spotify", "Taipei", dga, "Taipei", 5, dga)
	if err := BackfillEntities(); err != nil {
		t.Fatal(err)
	}
	dgaId, _, _ := GetOrCreateArtist(user, dga)
	bladee, _, _ := GetOrCreateArtist(user, "Bladee")
	dgaAlbum, _ := GetAlbumByName(user, "Bleach", dgaId)
	leak, _ := GetSongByKey(user, "BLEACH", dgaId, dgaAlbum.Id)
	realAlbum, _ := GetAlbumByName(user, "BLEACH", bladee)
	real, _ := GetSongByKey(user, "BLEACH", bladee, realAlbum.Id)

	for _, dup := range []DuplicatePlays{CountDuplicates, AbortOnDuplicates} {
		n, err := MoveSong(user, leak.Id, "Bladee, Ecco2k", "BLEACH", dup)
		if n != 1 || (dup == AbortOnDuplicates) != errors.Is(err, ErrDuplicatePlays) {
			t.Errorf("move with %v: %d duplicates, %v", dup, n, err)
		}
		if _, err := GetSongById(leak.Id); err != nil {
			t.Fatalf("move with %v changed things: %v", dup, err)
		}
	}
	removed, err := MoveSong(user, leak.Id, "Bladee, Ecco2k", "BLEACH", RemoveDuplicates)
	if err != nil || removed != 1 {
		t.Fatalf("move: removed %d, %v; want 1", removed, err)
	}

	// both spellings moved, onto the real album, and the real song took the leak's plays
	rows, _ := Pool.Query(ctx,
		`SELECT h.artist, h.album_name, ARRAY(SELECT a.name FROM unnest(h.artist_ids) WITH ORDINALITY u(id, i)
			JOIN artists a ON a.id = u.id ORDER BY i), s.artist_id, s.album_id
		FROM history h JOIN songs s ON s.id = h.song_id
		WHERE h.user_id = $1 AND lower(h.song_name) = 'bleach'`, user)
	n := 0
	for rows.Next() {
		var text, album string
		var credits []string
		var songArtist, songAlbum int
		rows.Scan(&text, &album, &credits, &songArtist, &songAlbum)
		n++
		if text != "Bladee, Ecco2k" || album != "BLEACH" || !slices.Equal(credits, []string{"Bladee", "Ecco2k"}) ||
			songArtist != bladee || songAlbum != realAlbum.Id {
			t.Errorf("a moved play reads %q on %q, credits %q, filed under artist %d album %d", text, album, credits,
				songArtist, songAlbum)
		}
	}
	if n != 4 {
		t.Errorf("%d BLEACH plays, want 4", n)
	}
	if plays, _ := GetSongStats(user, real.Id); plays != 3 {
		t.Errorf("the real BLEACH has %d plays, want 3", plays)
	}
	if _, err := GetAlbumById(dgaAlbum.Id); err == nil {
		t.Error("the leak's emptied album is still there")
	}
	if _, err := GetArtistById(dgaId); err != nil {
		t.Error("the uploader's artist went, though another of its songs is left")
	}

	// new plays of it from anywhere, in any case, go to the artists
	names, err := LoadNames(user)
	if err != nil {
		t.Fatal(err)
	}
	text, title, album, credits := names.Play(dga, "bleach", "Bleach", true)
	if text != "Bladee, Ecco2k" || title != "bleach" || album != "BLEACH" || !slices.Equal(credits, []string{"Bladee", "Ecco2k"}) {
		t.Errorf("a new play is saved as %q %q on %q crediting %q", text, title, album, credits)
	}

	// a whole album moves, keeping its cover
	taipei, _ := GetAlbumByName(user, "Taipei", dgaId)
	Pool.Exec(ctx, "UPDATE albums SET cover_url = 'taipei.jpg' WHERE id = $1", taipei.Id)
	if _, err := MoveAlbum(user, taipei.Id, "Bladee", RemoveDuplicates); err != nil {
		t.Fatal(err)
	}
	moved, err := GetAlbumById(taipei.Id)
	if err != nil || moved.ArtistId != bladee || moved.CoverUrl != "taipei.jpg" {
		t.Errorf("the moved album is %+v (%v); want it by Bladee with its cover", moved, err)
	}
	if _, err := GetArtistById(dgaId); err == nil {
		t.Error("the uploader's artist is still there with nothing left")
	}
	names, _ = LoadNames(user)
	if text, _, _, _ := names.Play(dga, "Another Leak", "TAIPEI", true); text != "Bladee" {
		t.Errorf("a new play from the moved album is by %q", text)
	}

	// rules follow the source artist when it's renamed
	other, _, _ := GetOrCreateArtist(user, "Old Uploader")
	Pool.Exec(ctx, `INSERT INTO play_rules VALUES ($1, 'Old Uploader', '', 'song', 'Bladee', '')`, user)
	if _, err := RenameArtist(user, other, "New Uploader", AbortOnDuplicates); err != nil {
		t.Fatal(err)
	}
	names, _ = LoadNames(user)
	if text, _, _, _ := names.Play("New Uploader", "Song", "", true); text != "Bladee" {
		t.Errorf("after renaming the source artist, a play is by %q", text)
	}
}
