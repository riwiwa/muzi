package db

import (
	"context"
	"errors"
	"fmt"
	"regexp"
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

// What a user's artist names need to read scrobbled artist text: where to split a list of
// artists, names that contain a separator but are one artist, and the former names of renamed or
// merged artists
type ArtistNames struct {
	separator *regexp.Regexp    // commas, and the user's delimiters with whitespace around them
	aliases   map[string]string // former name -> the artist's current name
	protected map[string]string // whole name, separators normalized (see pieces) -> the name as stored
}

// Separators the user hasn't set any: older installs had none
var DefaultArtistDelimiters = []string{"•"}

func LoadArtistNames(userId int) (ArtistNames, error) {
	return loadArtistNames(context.Background(), Pool, userId)
}

// A user's delimiters, from settings.artist_delimiters
func GetArtistDelimiters(userId int) ([]string, error) {
	return artistDelimiters(context.Background(), Pool, userId)
}

func artistDelimiters(ctx context.Context, q querier, userId int) ([]string, error) {
	var delimiters []string
	err := q.QueryRow(ctx,
		`SELECT COALESCE(ARRAY(SELECT jsonb_array_elements_text(settings->'artist_delimiters')), '{}')
		FROM users WHERE pk = $1`,
		userId).Scan(&delimiters)
	return delimiters, err
}

// Saves a user's delimiters, ignoring empty ones and commas, which always separate
func SetArtistDelimiters(userId int, delimiters []string) error {
	clean := []string{}
	for _, d := range delimiters {
		d = strings.TrimSpace(d)
		if d != "" && d != "," && !slices.Contains(clean, d) {
			clean = append(clean, d)
		}
	}
	_, err := Pool.Exec(context.Background(),
		`UPDATE users SET settings = jsonb_set(COALESCE(settings, '{}'), '{artist_delimiters}', to_jsonb($1::text[]))
		WHERE pk = $2`,
		clean, userId)
	return err
}

func separatorFor(delimiters []string) *regexp.Regexp {
	alts := []string{`\s*,\s*`}
	for _, d := range delimiters {
		alts = append(alts, `\s+`+regexp.QuoteMeta(d)+`\s+`)
	}
	return regexp.MustCompile(strings.Join(alts, "|"))
}

// Names with a separator are kept whole when Spotify, which credits artists one by one, credited
// them alone, when they are former names, or when they are in the split_ignore setting
func loadArtistNames(ctx context.Context, q querier, userId int) (ArtistNames, error) {
	n := ArtistNames{aliases: map[string]string{}, protected: map[string]string{}}
	delimiters, err := artistDelimiters(ctx, q, userId)
	if err != nil {
		return n, err
	}
	n.separator = separatorFor(delimiters)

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

	patterns := []string{"%,%"}
	for _, d := range delimiters {
		patterns = append(patterns, "%"+escapeLike(d)+"%")
	}
	rows, err = q.Query(ctx,
		`SELECT name FROM artists a WHERE user_id = $1 AND name LIKE ANY($2)
			AND EXISTS (SELECT 1 FROM history h WHERE h.artist_id = a.id AND h.platform = 'spotify')
		UNION SELECT name FROM artist_aliases WHERE user_id = $1 AND name LIKE ANY($2)
		UNION SELECT jsonb_array_elements_text(COALESCE(settings->'split_ignore', '[]'))
			FROM users WHERE pk = $1`,
		userId, patterns)
	if err != nil {
		return n, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return n, err
	}
	for _, name := range names {
		if parts, seps := n.pieces(name); len(parts) > 1 {
			n.protected[span(parts, seps, 0, len(parts))] = name
		}
	}
	return n, nil
}

// Splits text at separators into trimmed pieces, with the separator after each piece but the last
// normalized to ", " or " • " so the same names read the same however they were spaced
func (n ArtistNames) pieces(text string) (parts, seps []string) {
	last := 0
	for _, m := range n.separator.FindAllStringIndex(text, -1) {
		parts = append(parts, strings.TrimSpace(text[last:m[0]]))
		sep := strings.TrimSpace(text[m[0]:m[1]])
		if sep == "," {
			seps = append(seps, ", ")
		} else {
			seps = append(seps, " "+sep+" ")
		}
		last = m[1]
	}
	return append(parts, strings.TrimSpace(text[last:])), seps
}

// Pieces i up to j with the separators between them
func span(parts, seps []string, i, j int) string {
	var b strings.Builder
	for k := i; k < j; k++ {
		if k > i {
			b.WriteString(seps[k-1])
		}
		b.WriteString(parts[k])
	}
	return b.String()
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

// The artists in scrobbled artist text, which lists several separated by commas or the user's
// delimiters. A run of pieces spelling a name that is one artist ("Tyler, The Creator") is kept
// as that artist.
func (n ArtistNames) Split(text string) []string {
	parts, seps := n.pieces(text)
	var artists []string
	for i := 0; i < len(parts); {
		next := i + 1
		artist := parts[i]
		for j := len(parts); j > i+1; j-- {
			if name, ok := n.protected[span(parts, seps, i, j)]; ok {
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
	// their plays don't credit them yet, which is what usually marks them as one artist
	for _, name := range wholeNames {
		parts, seps := names.pieces(name)
		names.protected[span(parts, seps, 0, len(parts))] = name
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

	return relinkAndPrune(ctx, tx, userId, changed, leftover)
}

// After plays were re-credited: unlinks those whose song is filed under another artist than
// their first, so BackfillEntities files them again, then deletes songs, albums and artists among
// maybeUnused that nothing uses any more
func relinkAndPrune(ctx context.Context, tx pgx.Tx, userId int, changedPlays, maybeUnused []int) error {
	_, err := tx.Exec(ctx,
		`UPDATE history h SET song_id = NULL FROM songs s
		WHERE h.id = ANY($1) AND s.id = h.song_id AND s.artist_id IS DISTINCT FROM h.artist_id`,
		changedPlays)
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
		if _, err := tx.Exec(ctx, step, userId, maybeUnused); err != nil {
			return fmt.Errorf("removing unused artists: %w", err)
		}
	}
	return nil
}

// Credits each of a user's plays listing several artists (or credited to several) to the artists
// its text names, as the user's separators split it now, then tidies up as relinkAndPrune does.
// Run BackfillEntities afterwards to file unlinked plays under their songs again. Play text is
// left as is, so plays imported again still match it. Returns how many plays changed.
func ResplitArtists(userId int) (int, error) {
	ctx := context.Background()
	tx, err := Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	changed, err := resplitArtistsTx(ctx, tx, userId)
	if err != nil {
		return 0, err
	}
	return changed, tx.Commit(ctx)
}

func resplitArtistsTx(ctx context.Context, tx pgx.Tx, userId int) (int, error) {
	names, err := loadArtistNames(ctx, tx, userId)
	if err != nil {
		return 0, err
	}
	delimiters, err := artistDelimiters(ctx, tx, userId)
	if err != nil {
		return 0, err
	}
	patterns := []string{"%,%"}
	for _, d := range delimiters {
		patterns = append(patterns, "%"+escapeLike(d)+"%")
	}
	// plays credited to several artists too, in case a separator that split them was removed
	rows, err := tx.Query(ctx,
		`SELECT id, artist, artist_ids FROM history
		WHERE user_id = $1 AND (artist LIKE ANY($2) OR cardinality(artist_ids) > 1)`,
		userId, patterns)
	if err != nil {
		return 0, err
	}
	type play struct {
		id      int
		text    string
		credits []int
	}
	var plays []play
	for rows.Next() {
		var p play
		if err := rows.Scan(&p.id, &p.text, &p.credits); err != nil {
			rows.Close()
			return 0, err
		}
		plays = append(plays, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	ids := map[string]int{}
	var changed, old []int
	batch := &pgx.Batch{}
	for _, p := range plays {
		var credits []int
		for _, name := range names.Split(p.text) {
			id, ok := ids[name]
			if !ok {
				if id, _, err = getOrCreateArtist(ctx, tx, userId, name); err != nil {
					return 0, err
				}
				ids[name] = id
			}
			if !slices.Contains(credits, id) {
				credits = append(credits, id)
			}
		}
		if len(credits) == 0 || slices.Equal(credits, p.credits) {
			continue
		}
		batch.Queue("UPDATE history SET artist_id = $1, artist_ids = $2 WHERE id = $3", credits[0], credits, p.id)
		changed = append(changed, p.id)
		for _, id := range p.credits {
			if !slices.Contains(credits, id) && !slices.Contains(old, id) {
				old = append(old, id)
			}
		}
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return 0, fmt.Errorf("re-crediting plays: %w", err)
	}
	return len(changed), relinkAndPrune(ctx, tx, userId, changed, old)
}

// Gives users without separators the default ones and splits their plays by them
func addDefaultArtistDelimiters(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx,
		`UPDATE users SET settings = jsonb_set(COALESCE(settings, '{}'), '{artist_delimiters}', to_jsonb($1::text[]))
		WHERE COALESCE(jsonb_array_length(settings->'artist_delimiters'), 0) = 0
		RETURNING pk`,
		DefaultArtistDelimiters)
	if err != nil {
		return err
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return err
	}
	for _, userId := range users {
		if _, err := resplitArtistsTx(ctx, tx, userId); err != nil {
			return fmt.Errorf("user %d: %w", userId, err)
		}
	}
	return nil
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s)
}
