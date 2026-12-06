package db

import (
	"context"
	"slices"
	"testing"
	"time"
)

// Sets up plays the way Spotify imports used to save them, with comma names split apart, then
// checks the repair puts them back together
func TestRepairSplitArtists(t *testing.T) {
	useTestDB(t)
	ctx := context.Background()
	var user int
	err := Pool.QueryRow(ctx,
		"INSERT INTO users (username, password) VALUES ('split_' || md5(random()::text), 'x') RETURNING pk").Scan(&user)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		Pool.Exec(ctx, "DELETE FROM history WHERE user_id = $1; DELETE FROM users WHERE pk = $1", user)
	})

	at := time.Date(2024, 7, 1, 12, 0, 0, 0, time.UTC)
	n := 0
	play := func(platform, song, album, text string, credits ...string) {
		t.Helper()
		var ids []int
		for _, c := range credits {
			id, _, err := GetOrCreateArtist(user, c)
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		n++
		_, err := Pool.Exec(ctx,
			`INSERT INTO history (user_id, timestamp, song_name, artist, album_name, platform, artist_id, artist_ids)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			user, at.Add(time.Duration(n)*time.Minute), song, text, album, platform, ids[0], ids)
		if err != nil {
			t.Fatal(err)
		}
	}
	play("spotify", "EARFQUAKE", "IGOR", "Tyler, The Creator", "Tyler", "The Creator")
	play("spotify", "EARFQUAKE", "IGOR", "Tyler, The Creator", "Tyler", "The Creator")
	play("lastfm", "SEE YOU AGAIN", "Flower Boy", "Tyler, The Creator, Kali Uchis", "Tyler", "The Creator", "Kali Uchis")
	play("spotify", "Ohio", "", "Crosby, Stills, Nash & Young", "Crosby", "Stills", "Nash & Young")
	play("spotify", "Wooden Ships", "", "Crosby, Stills & Nash", "Crosby", "Stills & Nash")
	play("spotify", "Kids", "", "Dream, Ivory", "Dream", "Ivory")
	play("lastfm", "Real Dream Song", "", "Dream", "Dream") // a separate artist named Dream
	if err := BackfillEntities(); err != nil {
		t.Fatal(err)
	}
	// a fragment's image, looked up by its own name, shows some other artist
	Pool.Exec(ctx, "UPDATE artists SET image_url = 'wrong.jpg', image_source = 'deezer' WHERE user_id = $1 AND name = 'Tyler'", user)

	tx, err := Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := repairSplitArtists(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := BackfillEntities(); err != nil {
		t.Fatal(err)
	}

	credits := func(song string) [][]string {
		rows, err := Pool.Query(ctx,
			`SELECT ARRAY(SELECT a.name FROM unnest(h.artist_ids) WITH ORDINALITY u(id, i)
				JOIN artists a ON a.id = u.id ORDER BY i)
			FROM history h WHERE h.user_id = $1 AND h.song_name = $2 ORDER BY h.id`, user, song)
		if err != nil {
			t.Fatal(err)
		}
		var all [][]string
		for rows.Next() {
			var names []string
			rows.Scan(&names)
			all = append(all, names)
		}
		return all
	}
	for _, c := range []struct {
		song string
		want []string
	}{
		{"EARFQUAKE", []string{"Tyler, The Creator"}},
		{"SEE YOU AGAIN", []string{"Tyler, The Creator", "Kali Uchis"}},
		{"Ohio", []string{"Crosby, Stills, Nash & Young"}},
		{"Wooden Ships", []string{"Crosby, Stills & Nash"}},
		{"Kids", []string{"Dream, Ivory"}},
		{"Real Dream Song", []string{"Dream"}},
	} {
		for _, got := range credits(c.song) {
			if !slices.Equal(got, c.want) {
				t.Errorf("%s is credited to %q, want %q", c.song, got, c.want)
			}
		}
	}

	// songs and albums follow, and fragments nothing uses are gone
	var songArtist, albumArtist, image string
	Pool.QueryRow(ctx,
		`SELECT a.name, al_a.name FROM songs s JOIN artists a ON a.id = s.artist_id
		JOIN albums al ON al.id = s.album_id JOIN artists al_a ON al_a.id = al.artist_id
		WHERE s.user_id = $1 AND s.title = 'EARFQUAKE'`, user).Scan(&songArtist, &albumArtist)
	if songArtist != "Tyler, The Creator" || albumArtist != "Tyler, The Creator" {
		t.Errorf("EARFQUAKE is filed under %q on an album by %q", songArtist, albumArtist)
	}
	var songs int
	Pool.QueryRow(ctx, "SELECT count(*) FROM songs WHERE user_id = $1 AND title = 'EARFQUAKE'", user).Scan(&songs)
	if songs != 1 {
		t.Errorf("%d EARFQUAKE songs, want 1", songs)
	}
	Pool.QueryRow(ctx, "SELECT COALESCE(image_url, '') FROM artists WHERE user_id = $1 AND name = 'Tyler, The Creator'",
		user).Scan(&image)
	if image != "" {
		t.Errorf("the rejoined artist kept the fragment's image %q", image)
	}
	var left []string
	rows, _ := Pool.Query(ctx, "SELECT name FROM artists WHERE user_id = $1 ORDER BY name", user)
	for rows.Next() {
		var name string
		rows.Scan(&name)
		left = append(left, name)
	}
	want := []string{"Crosby, Stills & Nash", "Crosby, Stills, Nash & Young", "Dream", "Dream, Ivory", "Kali Uchis",
		"Tyler, The Creator"}
	if !slices.Equal(left, want) {
		t.Errorf("artists left: %q, want %q", left, want)
	}
}

func TestResplitArtists(t *testing.T) {
	useTestDB(t)
	ctx := context.Background()
	var user int
	err := Pool.QueryRow(ctx,
		`INSERT INTO users (username, password, settings)
		VALUES ('resplit_' || md5(random()::text), 'x', '{"artist_delimiters": []}') RETURNING pk`).Scan(&user)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		Pool.Exec(ctx, "DELETE FROM history WHERE user_id = $1; DELETE FROM users WHERE pk = $1", user)
	})

	at := time.Date(2024, 8, 1, 12, 0, 0, 0, time.UTC)
	n := 0
	play := func(platform, song, text string) {
		t.Helper()
		names, err := LoadArtistNames(user)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int
		for _, a := range names.Split(text) {
			id, _, err := GetOrCreateArtist(user, a)
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		n++
		_, err = Pool.Exec(ctx,
			`INSERT INTO history (user_id, timestamp, song_name, artist, album_name, platform, artist_id, artist_ids)
			VALUES ($1, $2, $3, $4, 'Record', $5, $6, $7)`,
			user, at.Add(time.Duration(n)*time.Minute), song, text, platform, ids[0], ids)
		if err != nil {
			t.Fatal(err)
		}
	}
	play("lastfm", "Obedient", "Bladee • Ecco2k")
	play("lastfm", "Obedient", "Bladee • Ecco2k")
	play("lastfm", "Be Nice 2 Me", "Bladee")
	play("spotify", "Song", "A • B") // Spotify credits one artist named this
	if err := BackfillEntities(); err != nil {
		t.Fatal(err)
	}
	credits := func(song string) []string {
		var names []string
		Pool.QueryRow(ctx,
			`SELECT ARRAY(SELECT a.name FROM unnest(h.artist_ids) WITH ORDINALITY u(id, i)
				JOIN artists a ON a.id = u.id ORDER BY i)
			FROM history h WHERE h.user_id = $1 AND h.song_name = $2 LIMIT 1`, user, song).Scan(&names)
		return names
	}
	artistExists := func(name string) bool {
		var exists bool
		Pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM artists WHERE user_id = $1 AND name = $2)", user, name).Scan(&exists)
		return exists
	}
	if got := credits("Obedient"); !slices.Equal(got, []string{"Bladee • Ecco2k"}) {
		t.Fatalf("before: credited %q", got)
	}

	if err := SetArtistDelimiters(user, []string{" • ", ",", ""}); err != nil {
		t.Fatal(err)
	}
	if got, _ := GetArtistDelimiters(user); !slices.Equal(got, []string{"•"}) {
		t.Errorf("saved separators %q, want [•]", got)
	}
	changed, err := ResplitArtists(user)
	if err != nil {
		t.Fatal(err)
	}
	if err := BackfillEntities(); err != nil {
		t.Fatal(err)
	}
	if changed != 2 {
		t.Errorf("%d plays changed, want 2", changed)
	}
	if got := credits("Obedient"); !slices.Equal(got, []string{"Bladee", "Ecco2k"}) {
		t.Errorf("split play credited %q", got)
	}
	if got := credits("Song"); !slices.Equal(got, []string{"A • B"}) {
		t.Errorf("Spotify's single artist credited %q", got)
	}
	var text, songArtist string
	var songs int
	Pool.QueryRow(ctx,
		`SELECT h.artist, a.name FROM history h JOIN songs s ON s.id = h.song_id JOIN artists a ON a.id = s.artist_id
		WHERE h.user_id = $1 AND h.song_name = 'Obedient' LIMIT 1`, user).Scan(&text, &songArtist)
	Pool.QueryRow(ctx, "SELECT count(*) FROM songs WHERE user_id = $1 AND title = 'Obedient'", user).Scan(&songs)
	if text != "Bladee • Ecco2k" || songArtist != "Bladee" || songs != 1 {
		t.Errorf("play reads %q, its song is by %q, %d songs; want the text kept, Bladee, 1", text, songArtist, songs)
	}
	if artistExists("Bladee • Ecco2k") {
		t.Error("the combined artist is still there")
	}
	if names, _ := LoadArtistNames(user); !slices.Equal(names.Split("Ecco2k • Bladee"), []string{"Ecco2k", "Bladee"}) {
		t.Error("new plays aren't split by the separator")
	}

	// without the separator, plays go back to one combined artist
	if err := SetArtistDelimiters(user, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ResplitArtists(user); err != nil {
		t.Fatal(err)
	}
	if got := credits("Obedient"); !slices.Equal(got, []string{"Bladee • Ecco2k"}) {
		t.Errorf("after removing the separator, credited %q", got)
	}
	// Bladee keeps their own play; Ecco2k had only the combined ones
	if artistExists("Ecco2k") || !artistExists("Bladee") {
		t.Errorf("Ecco2k exists: %v, Bladee exists: %v; want false, true", artistExists("Ecco2k"), artistExists("Bladee"))
	}
}
