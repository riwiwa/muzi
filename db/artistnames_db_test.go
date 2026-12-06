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

// The SQL version of SplitTitle's base title must agree with it, or top tracks and song pages
// wouldn't group songs the way they're credited
func TestBaseTitleSQL(t *testing.T) {
	useTestDB(t)
	for _, title := range []string{"Seen A Lot Of Things (feat. ksuuvi)", "Alive (with Offset & 2 Chainz)",
		"Song [Feat. A] (Live)", "Baby I'm Yours - feat. Irfrane", "bladeecity Ft. Yung Lean",
		"Song (FEATURING A) (with B)", "Benzo (With Me Eternal)", "Song feat. A (Remix)", "(feat. X)", "Plain"} {
		var got string
		if err := Pool.QueryRow(context.Background(), "SELECT "+baseTitleSQL("$1::text"), title).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if want, _ := SplitTitle(title); got != want {
			t.Errorf("SQL base title of %q is %q, Go's is %q", title, got, want)
		}
	}
}

// A song scrobbled as "xaviersobased & ksuuvi" locally and as "... (feat. ksuuvi)" by xaviersobased
// on Spotify
func TestSplitArtistAndFeaturedCredits(t *testing.T) {
	useTestDB(t)
	ctx := context.Background()
	var user int
	err := Pool.QueryRow(ctx,
		`INSERT INTO users (username, password) VALUES ('splitartist_' || md5(random()::text), 'x') RETURNING pk`).Scan(&user)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		Pool.Exec(ctx, "DELETE FROM history WHERE user_id = $1; DELETE FROM users WHERE pk = $1", user)
	})

	at := time.Date(2024, 9, 1, 12, 0, 0, 0, time.UTC)
	n := 0
	play := func(platform, song, text string, credits ...string) {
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
			`INSERT INTO history (user_id, timestamp, song_name, artist, album_name, platform, artist_id, artist_ids, ms_played)
			VALUES ($1, $2, $3, $4, 'Xavier', $5, $6, $7, 1000)`,
			user, at.Add(time.Duration(n)*time.Hour), song, text, platform, ids[0], ids)
		if err != nil {
			t.Fatal(err)
		}
	}
	play("spotify", "Seen A Lot Of Things (feat. ksuuvi)", "xaviersobased", "xaviersobased")
	play("spotify", "Seen A Lot Of Things (feat. ksuuvi)", "xaviersobased", "xaviersobased")
	play("listenbrainz", "Seen A Lot Of Things", "xaviersobased & ksuuvi", "xaviersobased & ksuuvi")
	play("listenbrainz", "Other Song", "xaviersobased & ksuuvi", "xaviersobased & ksuuvi")
	// the same listen also saved as already split, which the split makes a duplicate
	n--
	play("lastfm", "Other Song", "xaviersobased, ksuuvi", "xaviersobased", "ksuuvi")
	if err := BackfillEntities(); err != nil {
		t.Fatal(err)
	}

	// the featured-credits migration
	tx, err := Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resplitArtistsTx(ctx, tx, user); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	credits := func(where string) [][]string {
		rows, err := Pool.Query(ctx,
			`SELECT ARRAY(SELECT a.name FROM unnest(h.artist_ids) WITH ORDINALITY u(id, i)
				JOIN artists a ON a.id = u.id ORDER BY i)
			FROM history h WHERE h.user_id = $1 AND `+where+` ORDER BY h.timestamp`, user)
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
	for _, got := range credits("platform = 'spotify'") {
		if !slices.Equal(got, []string{"xaviersobased", "ksuuvi"}) {
			t.Errorf("Spotify play featuring ksuuvi credits %q", got)
		}
	}

	var combined int
	Pool.QueryRow(ctx, "SELECT id FROM artists WHERE user_id = $1 AND name = 'xaviersobased & ksuuvi'", user).Scan(&combined)
	if _, err := SplitArtist(user, combined, "xaviersobased", RemoveDuplicates); err != ErrNotSeveralArtists {
		t.Errorf("splitting into one artist: %v, want ErrNotSeveralArtists", err)
	}
	removed, err := SplitArtist(user, combined, "xaviersobased, ksuuvi", AbortOnDuplicates)
	if err != ErrDuplicatePlays || removed != 1 {
		t.Fatalf("split with a duplicate: %d, %v; want 1, ErrDuplicatePlays", removed, err)
	}
	if removed, err = SplitArtist(user, combined, "xaviersobased, ksuuvi", RemoveDuplicates); err != nil || removed != 1 {
		t.Fatalf("split: removed %d, %v", removed, err)
	}
	for _, got := range credits("platform = 'listenbrainz' OR song_name = 'Other Song'") {
		if !slices.Equal(got, []string{"xaviersobased", "ksuuvi"}) {
			t.Errorf("a play of the split artist credits %q", got)
		}
	}
	var texts []string
	rows, _ := Pool.Query(ctx, "SELECT DISTINCT artist FROM history WHERE user_id = $1 AND platform <> 'spotify'", user)
	for rows.Next() {
		var s string
		rows.Scan(&s)
		texts = append(texts, s)
	}
	if !slices.Equal(texts, []string{"xaviersobased, ksuuvi"}) {
		t.Errorf("plays of the split artist read %q", texts)
	}
	if _, err := GetArtistById(combined); err == nil {
		t.Error("the combined artist is still there")
	}
	var orphans int
	Pool.QueryRow(ctx, `SELECT count(*) FROM history h LEFT JOIN songs s ON s.id = h.song_id
		WHERE h.user_id = $1 AND (s.id IS NULL OR s.artist_id <> h.artist_id)`, user).Scan(&orphans)
	if orphans != 0 {
		t.Errorf("%d plays aren't filed under a song by their first artist", orphans)
	}

	// scrobbles still using the old name split the same way
	names, err := LoadArtistNames(user)
	if err != nil {
		t.Fatal(err)
	}
	if got := names.Canonical("xaviersobased & ksuuvi"); got != "xaviersobased, ksuuvi" {
		t.Errorf("a new scrobble by the old name reads %q", got)
	}

	// an artist renamed to a list (before renames could split) is split by re-crediting, and the
	// name it was renamed from keeps meaning those artists
	play("listenbrainz", "Third Song", "Duo & Pair", "Duo & Pair")
	var duo int
	Pool.QueryRow(ctx, "SELECT id FROM artists WHERE user_id = $1 AND name = 'Duo & Pair'", user).Scan(&duo)
	if _, err := RenameArtist(user, duo, "Duo, Pair", RemoveDuplicates); err != nil {
		t.Fatal(err)
	}
	if _, err := ResplitArtists(user); err != nil {
		t.Fatal(err)
	}
	if got := credits("song_name = 'Third Song'"); len(got) != 1 || !slices.Equal(got[0], []string{"Duo", "Pair"}) {
		t.Errorf("play of an artist renamed to a list credits %q", got)
	}
	if names, _ := LoadArtistNames(user); !slices.Equal(names.Credits(names.Canonical("Duo & Pair"), "x"),
		[]string{"Duo", "Pair"}) {
		t.Error("the name the artist was renamed from no longer splits")
	}

	// one song in top tracks and on its page, whatever the title credits
	top, err := GetTopTracks(user, 10, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(top) != 3 || top[0].SongName != "Seen A Lot Of Things" || top[0].Artist != "xaviersobased" || top[0].ListenCount != 3 {
		t.Errorf("top tracks: %+v; want Seen A Lot Of Things by xaviersobased with 3 plays first", top)
	}
	xavier, _ := GetArtistByName(user, "xaviersobased")
	songs, err := GetSongsByName(user, "Seen A Lot Of Things (feat. ksuuvi)", xavier.Id)
	if err != nil || len(songs) != 2 || songs[0].Title != "Seen A Lot Of Things (feat. ksuuvi)" {
		t.Errorf("song page finds %+v (%v); want both titles, the exact one first", songs, err)
	}
}
