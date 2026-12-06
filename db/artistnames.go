package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Either the pool or a transaction
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// What a user's artist names need to read scrobbled artist text: the former names of renamed or
// merged artists, and names that contain a comma, which mustn't be split into several artists
type ArtistNames struct {
	aliases   map[string]string // former name -> the artist's current name
	protected map[string]string // comma name with its parts joined by ", " -> the name as stored
}

func LoadArtistNames(userId int) (ArtistNames, error) {
	return loadArtistNames(context.Background(), Pool, userId)
}

// Comma names come from the user's artists (single-artist sources like Spotify create them whole),
// former names, and the split_ignore setting
func loadArtistNames(ctx context.Context, q querier, userId int) (ArtistNames, error) {
	n := ArtistNames{aliases: map[string]string{}, protected: map[string]string{}}
	rows, err := q.Query(ctx,
		`SELECT al.name, a.name FROM artist_aliases al JOIN artists a ON a.id = al.artist_id
		WHERE al.user_id = $1`,
		userId)
	if err != nil {
		return n, err
	}
	for rows.Next() {
		var alias, name string
		if err := rows.Scan(&alias, &name); err != nil {
			rows.Close()
			return n, err
		}
		n.aliases[alias] = name
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return n, err
	}

	rows, err = q.Query(ctx,
		`SELECT name FROM artists WHERE user_id = $1 AND name LIKE '%,%'
		UNION SELECT name FROM artist_aliases WHERE user_id = $1 AND name LIKE '%,%'
		UNION SELECT jsonb_array_elements_text(COALESCE(settings->'split_ignore', '[]'))
			FROM users WHERE pk = $1`,
		userId)
	if err != nil {
		return n, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return n, err
	}
	for _, name := range names {
		n.protected[joinParts(splitParts(name))] = name
	}
	return n, nil
}

// Comma-separated parts, trimmed
func splitParts(text string) []string {
	parts := strings.Split(text, ",")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
	}
	return parts
}

func joinParts(parts []string) string {
	return strings.Join(parts, ", ")
}

// The artists in scrobbled artist text, which lists several separated by commas. A run of parts
// that spells a known comma name ("Tyler, The Creator") is kept as that one artist.
func (n ArtistNames) Split(text string) []string {
	// TODO: also split on the user's settings.artist_delimiters, not only ","
	parts := splitParts(text)
	var artists []string
	for i := 0; i < len(parts); {
		next := i + 1
		artist := parts[i]
		for j := len(parts); j > i+1; j-- {
			if name, ok := n.protected[joinParts(parts[i:j])]; ok {
				artist, next = name, j
				break
			}
		}
		if artist != "" && !slices.Contains(artists, artist) {
			artists = append(artists, artist)
		}
		i = next
	}
	return artists
}

// A single artist's current name, for sources that name one artist rather than a list
func (n ArtistNames) Resolve(name string) string {
	if current, ok := n.aliases[name]; ok {
		return current
	}
	return name
}

// Rewrites scrobbled artist text so former names read as their artist's current name. Text
// without a former name is returned as is; text with one is rejoined with ", ", listing each
// artist once. Plays are stored this way, and renaming an artist rewrites the plays already saved
// the same way, so duplicate checks, which compare this text, keep matching.
func (n ArtistNames) Canonical(text string) string {
	artists := n.Split(text)
	changed := false
	for i, a := range artists {
		if current, ok := n.aliases[a]; ok {
			artists[i] = current
			changed = true
		}
	}
	if !changed {
		return text
	}
	var unique []string
	for _, a := range artists {
		if !slices.Contains(unique, a) {
			unique = append(unique, a)
		}
	}
	return joinParts(unique)
}

// Spotify imports used to split their single artist name on commas, filing plays by "Tyler, The
// Creator" under "Tyler" and "The Creator". Creates the whole-name artists, re-credits every play
// naming one, and folds each fragment that nothing else uses into the one name it came from.
// Plays whose song is still filed under another artist are unlinked from it, so BackfillEntities
// files them again on startup, and fragments left with nothing are deleted.
func repairSplitArtists(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx,
		`SELECT DISTINCT user_id, artist FROM history
		WHERE platform = 'spotify' AND artist LIKE '%,%' ORDER BY user_id, artist`)
	if err != nil {
		return err
	}
	byUser := map[int][]string{}
	var users []int
	for rows.Next() {
		var userId int
		var name string
		if err := rows.Scan(&userId, &name); err != nil {
			rows.Close()
			return err
		}
		if byUser[userId] == nil {
			users = append(users, userId)
		}
		byUser[userId] = append(byUser[userId], name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, userId := range users {
		if err := repairUserSplitArtists(ctx, tx, userId, byUser[userId]); err != nil {
			return fmt.Errorf("user %d: %w", userId, err)
		}
	}
	return nil
}

func repairUserSplitArtists(ctx context.Context, tx pgx.Tx, userId int, wholeNames []string) error {
	ids := map[string]int{}
	artistId := func(name string) (int, error) {
		if id, ok := ids[name]; ok {
			return id, nil
		}
		id, _, err := getOrCreateArtist(ctx, tx, userId, name)
		ids[name] = id
		return id, err
	}

	var created []int
	owners := map[string][]int{} // fragment name -> whole-name artists it came from
	var patterns []string
	for _, name := range wholeNames {
		id, isNew, err := getOrCreateArtist(ctx, tx, userId, name)
		if err != nil {
			return err
		}
		ids[name] = id
		if isNew {
			created = append(created, id)
		}
		for _, part := range splitParts(name) {
			if part != "" && !slices.Contains(owners[part], id) {
				owners[part] = append(owners[part], id)
			}
		}
		patterns = append(patterns, "%"+escapeLike(splitParts(name)[0])+"%")
	}
	names, err := loadArtistNames(ctx, tx, userId)
	if err != nil {
		return err
	}

	// re-credit plays whose text names a whole name
	rows, err := tx.Query(ctx, "SELECT id, artist FROM history WHERE user_id = $1 AND artist LIKE ANY($2)",
		userId, patterns)
	if err != nil {
		return err
	}
	type play struct {
		id   int
		text string
	}
	var plays []play
	for rows.Next() {
		var p play
		if err := rows.Scan(&p.id, &p.text); err != nil {
			rows.Close()
			return err
		}
		plays = append(plays, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var changed []int
	batch := &pgx.Batch{}
	for _, p := range plays {
		artists := names.Split(p.text)
		if !slices.ContainsFunc(artists, func(a string) bool { return strings.Contains(a, ",") }) {
			continue
		}
		var credits []int
		for _, a := range artists {
			id, err := artistId(a)
			if err != nil {
				return err
			}
			credits = append(credits, id)
		}
		batch.Queue("UPDATE history SET artist_id = $1, artist_ids = $2 WHERE id = $3", credits[0], credits, p.id)
		changed = append(changed, p.id)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("re-crediting plays: %w", err)
	}

	// fragments nothing else uses, from a single whole name, become that artist
	var leftover []int
	for fragment, from := range owners {
		var id int
		err := tx.QueryRow(ctx, "SELECT id FROM artists WHERE user_id = $1 AND name = $2", userId, fragment).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		var used bool
		err = tx.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM history WHERE user_id = $1 AND (artist_id = $2 OR $2 = ANY(artist_ids)))",
			userId, id).Scan(&used)
		if err != nil {
			return err
		}
		if used || len(from) != 1 {
			leftover = append(leftover, id)
			continue
		}
		if err := mergeArtistsTx(ctx, tx, userId, id, from[0]); err != nil {
			return fmt.Errorf("folding %q: %w", fragment, err)
		}
	}

	// images and IDs looked up for a fragment's name belong to some other artist
	_, err = tx.Exec(ctx,
		`UPDATE artists SET
			image_url = CASE WHEN image_source = 'custom' THEN image_url END,
			image_source = CASE WHEN image_source = 'custom' THEN image_source END,
			image_fetched_at = NULL, image_spotify_checked = FALSE,
			spotify_id = NULL, musicbrainz_id = NULL
		WHERE id = ANY($1)`,
		created)
	if err != nil {
		return err
	}

	_, err = tx.Exec(ctx,
		`UPDATE history h SET song_id = NULL FROM songs s
		WHERE h.id = ANY($1) AND s.id = h.song_id AND s.artist_id IS DISTINCT FROM h.artist_id`,
		changed)
	if err != nil {
		return fmt.Errorf("unlinking songs: %w", err)
	}
	for _, step := range []string{
		`DELETE FROM songs s WHERE s.user_id = $1 AND s.artist_id = ANY($2)
			AND NOT EXISTS (SELECT 1 FROM history h WHERE h.song_id = s.id)`,
		`DELETE FROM albums al WHERE al.user_id = $1 AND al.artist_id = ANY($2)
			AND NOT EXISTS (SELECT 1 FROM songs s WHERE s.album_id = al.id)`,
		`DELETE FROM artists a WHERE a.user_id = $1 AND a.id = ANY($2)
			AND NOT EXISTS (SELECT 1 FROM history h WHERE h.user_id = $1 AND (h.artist_id = a.id OR a.id = ANY(h.artist_ids)))
			AND NOT EXISTS (SELECT 1 FROM songs s WHERE s.artist_id = a.id)
			AND NOT EXISTS (SELECT 1 FROM albums al WHERE al.artist_id = a.id)`,
	} {
		if _, err := tx.Exec(ctx, step, userId, leftover); err != nil {
			return fmt.Errorf("removing unused fragments: %w", err)
		}
	}
	return nil
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s)
}
