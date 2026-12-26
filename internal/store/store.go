// Package store keeps everything in one SQLite file. The service and the commands open it at the same time,
// so every change of a delivery's state checks the state it comes from.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Pepebits/crossbits/internal/recipe"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
)

const fileName = "crossbits.db"

var (
	ErrNotFound = text.Errorf("not found")
	ErrExists   = text.Errorf("that name is already in use")
)

// Each entry takes the schema one version further. Never edit one that was released: add another.
var migrations = []string{`
CREATE TABLE meta (
	key   TEXT PRIMARY KEY,
	value BLOB NOT NULL
) STRICT;
CREATE TABLE connections (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	name       TEXT NOT NULL UNIQUE,
	kind       TEXT NOT NULL,
	address    TEXT NOT NULL,
	secret     BLOB NOT NULL,
	updated_at INTEGER NOT NULL
) STRICT;
CREATE TABLE recipes (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	name         TEXT NOT NULL UNIQUE,
	source_id    INTEGER NOT NULL REFERENCES connections(id),
	filter       TEXT NOT NULL,
	delay_ms     INTEGER NOT NULL,
	dry_run      INTEGER NOT NULL,
	paused       INTEGER NOT NULL DEFAULT 0,
	pause_reason TEXT NOT NULL DEFAULT '',
	since        INTEGER NOT NULL,
	burst_since  INTEGER NOT NULL
) STRICT;
CREATE TABLE recipe_targets (
	recipe_id INTEGER NOT NULL REFERENCES recipes(id) ON DELETE CASCADE,
	target_id INTEGER NOT NULL REFERENCES connections(id),
	template  TEXT NOT NULL,
	PRIMARY KEY (recipe_id, target_id)
) STRICT;
CREATE TABLE items (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	source_id    INTEGER NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
	external_id  TEXT NOT NULL,
	title        TEXT NOT NULL,
	url          TEXT NOT NULL,
	published_at INTEGER NOT NULL,
	UNIQUE (source_id, external_id)
) STRICT;
CREATE TABLE deliveries (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	item_id    INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
	target_id  INTEGER NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
	recipe_id  INTEGER REFERENCES recipes(id) ON DELETE SET NULL,
	state      TEXT NOT NULL CHECK (state IN
		('pending', 'sending', 'sent', 'dry-run', 'doubtful', 'failed', 'cancelled', 'expired')),
	manual     INTEGER NOT NULL,
	attempts   INTEGER NOT NULL DEFAULT 0,
	due_at     INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	sent_at    INTEGER,
	remote_url TEXT NOT NULL DEFAULT '',
	note       TEXT NOT NULL DEFAULT '',
	UNIQUE (item_id, target_id)
) STRICT;
CREATE INDEX deliveries_due ON deliveries (state, due_at);
CREATE TABLE notices (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	created_at INTEGER NOT NULL,
	text       TEXT NOT NULL,
	alerted    INTEGER NOT NULL DEFAULT 0
) STRICT;
`, `
CREATE TABLE sessions (
	hash       BLOB PRIMARY KEY,
	kind       TEXT NOT NULL CHECK (kind IN ('link', 'session')),
	expires_at INTEGER NOT NULL
) STRICT;
ALTER TABLE recipe_targets ADD COLUMN since INTEGER NOT NULL DEFAULT 0;
`, `
ALTER TABLE items ADD COLUMN data TEXT NOT NULL DEFAULT '';
`, `
ALTER TABLE connections ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0;
`}

type Store struct {
	db *sql.DB
}

// Open opens the database in dir and brings its schema up to date.
func Open(ctx context.Context, dir string) (*Store, error) {
	path := filepath.Join(dir, fileName)
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("data folder: %w", err)
	}
	q := url.Values{"_txlock": {"immediate"}, "_pragma": {
		"busy_timeout(10000)", "journal_mode(WAL)", "synchronous(FULL)", "foreign_keys(ON)",
		"temp_store(MEMORY)", "cache_size(-1024)",
	}}
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	// One connection: SQLite has one writer anyway, and it keeps memory low.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		if version > len(migrations) {
			return fmt.Errorf("the database is from a newer version of CrossBits (schema %d)", version)
		}
		for ; version < len(migrations); version++ {
			if _, err := tx.ExecContext(ctx, migrations[version]); err != nil {
				return fmt.Errorf("schema %d: %w", version+1, err)
			}
			if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version+1)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) tx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Backup writes a consistent copy while the service runs. The file must not exist.
func (s *Store) Backup(ctx context.Context, path string) error {
	_, err := s.db.ExecContext(ctx, "VACUUM INTO ?", path)
	return err
}

// ---------- meta ----------

func (s *Store) Meta(ctx context.Context, key string) ([]byte, error) {
	var v []byte
	err := s.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = ?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return v, err
}

func (s *Store) SetMeta(ctx context.Context, key string, value []byte) error {
	_, err := s.db.ExecContext(ctx,
		"INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value", key, value)
	return err
}

const keyCheck = "key_check"

// Unlock tells whether the vault holds the key of this database. The first key used becomes that key.
func (s *Store) Unlock(ctx context.Context, v *vault.Vault) error {
	if _, err := s.db.ExecContext(ctx, "INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT DO NOTHING",
		keyCheck, v.NewCheck()); err != nil {
		return err
	}
	check, err := s.Meta(ctx, keyCheck)
	if err != nil {
		return err
	}
	return v.Check(check)
}

// ---------- connections ----------

// Connection is a source or a target with its credential. Address is the blog's URL or the chat.
type Connection struct {
	ID        int64
	Name      string
	Kind      string
	Address   string
	UpdatedAt time.Time
	ExpiresAt time.Time // when the credential stops working. Zero is never
	sealed    []byte
}

func (c Connection) expiry() int64 {
	if c.ExpiresAt.IsZero() {
		return 0
	}
	return ms(c.ExpiresAt)
}

func (c Connection) context() string { return fmt.Sprintf("connection/%d/%s", c.ID, c.Kind) }

func (c Connection) Secret(v *vault.Vault) (vault.Secret, error) {
	return v.Open(c.context(), c.sealed)
}

func (s *Store) AddConnection(ctx context.Context, v *vault.Vault, c Connection, secret vault.Secret) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		// The credential is bound to the row's id, so the row comes first.
		res, err := tx.ExecContext(ctx, `INSERT INTO connections (name, kind, address, secret, updated_at, expires_at)
			VALUES (?, ?, ?, x'', ?, ?) ON CONFLICT (name) DO NOTHING`, c.Name, c.Kind, c.Address, ms(time.Now()), c.expiry())
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrExists
		}
		if c.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE connections SET secret = ? WHERE id = ?", v.Seal(c.context(), secret), c.ID)
		return err
	})
}

func (s *Store) RenameConnection(ctx context.Context, id int64, name string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var taken int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM connections WHERE name = ? AND id != ?", name, id).Scan(&taken); err != nil {
			return err
		}
		if taken > 0 {
			return ErrExists
		}
		_, err := tx.ExecContext(ctx, "UPDATE connections SET name = ? WHERE id = ?", name, id)
		return err
	})
}

// SetSecret saves another credential and when it expires, which is c.ExpiresAt.
func (s *Store) SetSecret(ctx context.Context, v *vault.Vault, c Connection, secret vault.Secret) error {
	_, err := s.db.ExecContext(ctx, "UPDATE connections SET secret = ?, updated_at = ?, expires_at = ? WHERE id = ?",
		v.Seal(c.context(), secret), ms(time.Now()), c.expiry(), c.ID)
	return err
}

// RenewSecret is SetSecret when nobody has changed the credential, or the master key, since c was read.
func (s *Store) RenewSecret(ctx context.Context, v *vault.Vault, c Connection, secret vault.Secret) (bool, error) {
	res, err := s.db.ExecContext(ctx, "UPDATE connections SET secret = ?, updated_at = ?, expires_at = ? WHERE id = ? AND secret = ?",
		v.Seal(c.context(), secret), ms(time.Now()), c.expiry(), c.ID, c.sealed)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

const connectionColumns = "id, name, kind, address, updated_at, expires_at, secret"

func scanConnection(row interface{ Scan(...any) error }) (c Connection, err error) {
	var updated, expires int64
	err = row.Scan(&c.ID, &c.Name, &c.Kind, &c.Address, &updated, &expires, &c.sealed)
	c.UpdatedAt, c.ExpiresAt = at(updated), at(expires)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return c, err
}

func (s *Store) Connections(ctx context.Context) ([]Connection, error) {
	return list(ctx, s.db, scanConnection, "SELECT "+connectionColumns+" FROM connections ORDER BY id")
}

func (s *Store) Connection(ctx context.Context, name string) (Connection, error) {
	return scanConnection(s.db.QueryRowContext(ctx, "SELECT "+connectionColumns+" FROM connections WHERE name = ?", name))
}

func (s *Store) ConnectionByID(ctx context.Context, id int64) (Connection, error) {
	return scanConnection(s.db.QueryRowContext(ctx, "SELECT "+connectionColumns+" FROM connections WHERE id = ?", id))
}

func (s *Store) RemoveConnection(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var used int
		if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM recipes WHERE source_id = ?1) +
			(SELECT count(*) FROM recipe_targets WHERE target_id = ?1)`, id).Scan(&used); err != nil {
			return err
		}
		if used > 0 {
			return text.Errorf("a recipe uses it: remove the recipe first")
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM connections WHERE id = ?", id)
		return err
	})
}

// Rotate seals every credential again with another key, all or none.
func (s *Store) Rotate(ctx context.Context, from, to *vault.Vault) (int, error) {
	n := 0
	err := s.tx(ctx, func(tx *sql.Tx) error {
		connections, err := list(ctx, tx, scanConnection, "SELECT "+connectionColumns+" FROM connections")
		if err != nil {
			return err
		}
		for _, c := range connections {
			secret, err := c.Secret(from)
			if err != nil {
				return fmt.Errorf("%s: %w", c.Name, err)
			}
			if _, err := tx.ExecContext(ctx, "UPDATE connections SET secret = ? WHERE id = ?",
				to.Seal(c.context(), secret), c.ID); err != nil {
				return err
			}
		}
		n = len(connections)
		_, err = tx.ExecContext(ctx, "UPDATE meta SET value = ? WHERE key = ?", to.NewCheck(), keyCheck)
		return err
	})
	return n, err
}

// ---------- recipes ----------

type RecipeTarget struct {
	ID       int64
	Name     string
	Kind     string
	Template recipe.Template
	Since    time.Time // a target added later does not get what was published before
}

type Recipe struct {
	ID          int64
	Name        string
	SourceID    int64
	SourceName  string
	SourceKind  string
	Filter      recipe.Filter
	Delay       time.Duration
	DryRun      bool
	Paused      bool
	PauseReason text.Message
	Since       time.Time // what was published before counts as already seen
	BurstSince  time.Time // the burst count starts here, so resuming a recipe clears it
	Targets     []RecipeTarget
}

func (s *Store) AddRecipe(ctx context.Context, r Recipe) error {
	filter, err := json.Marshal(r.Filter)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO recipes (name, source_id, filter, delay_ms, dry_run, since, burst_since)
			VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT (name) DO NOTHING`,
			r.Name, r.SourceID, string(filter), r.Delay.Milliseconds(), r.DryRun, ms(r.Since), ms(r.Since))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrExists
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		for _, t := range r.Targets {
			if _, err := tx.ExecContext(ctx, "INSERT INTO recipe_targets (recipe_id, target_id, template) VALUES (?, ?, ?)",
				id, t.ID, string(t.Template)); err != nil {
				return err
			}
		}
		return nil
	})
}

const recipeQuery = `SELECT r.id, r.name, r.source_id, c.name, c.kind, r.filter, r.delay_ms, r.dry_run, r.paused, r.pause_reason,
	r.since, r.burst_since FROM recipes r JOIN connections c ON c.id = r.source_id`

func scanRecipe(row interface{ Scan(...any) error }) (r Recipe, err error) {
	var filter, reason string
	var delay, since, burst int64
	if err = row.Scan(&r.ID, &r.Name, &r.SourceID, &r.SourceName, &r.SourceKind, &filter, &delay, &r.DryRun, &r.Paused, &reason,
		&since, &burst); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrNotFound
		}
		return r, err
	}
	r.Delay, r.Since, r.BurstSince = time.Duration(delay)*time.Millisecond, at(since), at(burst)
	r.PauseReason = text.Decode(reason)
	err = json.Unmarshal([]byte(filter), &r.Filter)
	return r, err
}

func scanRecipeTarget(row interface{ Scan(...any) error }) (t RecipeTarget, err error) {
	var since int64
	err = row.Scan(&t.ID, &t.Name, &t.Kind, &t.Template, &since)
	t.Since = at(since)
	return t, err
}

func (s *Store) Recipes(ctx context.Context) ([]Recipe, error) {
	recipes, err := list(ctx, s.db, scanRecipe, recipeQuery+" ORDER BY r.id")
	for i := range recipes {
		if err == nil {
			err = s.loadTargets(ctx, &recipes[i])
		}
	}
	return recipes, err
}

func (s *Store) Recipe(ctx context.Context, name string) (Recipe, error) {
	r, err := scanRecipe(s.db.QueryRowContext(ctx, recipeQuery+" WHERE r.name = ?", name))
	if err == nil {
		err = s.loadTargets(ctx, &r)
	}
	return r, err
}

func (s *Store) loadTargets(ctx context.Context, r *Recipe) (err error) {
	r.Targets, err = list(ctx, s.db, scanRecipeTarget, `SELECT c.id, c.name, c.kind, t.template, t.since FROM recipe_targets t
		JOIN connections c ON c.id = t.target_id WHERE t.recipe_id = ? ORDER BY c.id`, r.ID)
	return err
}

func (s *Store) RecipeByID(ctx context.Context, id int64) (Recipe, error) {
	r, err := scanRecipe(s.db.QueryRowContext(ctx, recipeQuery+" WHERE r.id = ?", id))
	if err == nil {
		err = s.loadTargets(ctx, &r)
	}
	return r, err
}

// UpdateRecipe saves everything but the source and the pause. What the recipe did not publish before the
// change is not new because of it: a target that is added, or another filter, only count from now on.
func (s *Store) UpdateRecipe(ctx context.Context, r Recipe, now time.Time) error {
	filter, err := json.Marshal(r.Filter)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var used int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM recipes WHERE name = ? AND id <> ?", r.Name, r.ID).Scan(&used); err != nil {
			return err
		}
		if used > 0 {
			return ErrExists
		}
		if _, err := tx.ExecContext(ctx, `UPDATE recipes SET since = CASE WHEN filter = ?1 THEN since ELSE ?2 END,
			name = ?3, filter = ?1, delay_ms = ?4, dry_run = ?5 WHERE id = ?6`,
			string(filter), ms(now), r.Name, r.Delay.Milliseconds(), r.DryRun, r.ID); err != nil {
			return err
		}
		old, err := list(ctx, tx, scanRecipeTarget, `SELECT c.id, c.name, c.kind, t.template, t.since FROM recipe_targets t
			JOIN connections c ON c.id = t.target_id WHERE t.recipe_id = ?`, r.ID)
		if err != nil {
			return err
		}
		for _, o := range old {
			if slices.ContainsFunc(r.Targets, func(t RecipeTarget) bool { return t.ID == o.ID }) {
				continue
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM recipe_targets WHERE recipe_id = ? AND target_id = ?", r.ID, o.ID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET state = 'cancelled', note = ?
				WHERE recipe_id = ? AND target_id = ? AND state = 'pending'`,
				text.New("the recipe does not publish there any more").Encode(), r.ID, o.ID); err != nil {
				return err
			}
		}
		for _, t := range r.Targets {
			if _, err := tx.ExecContext(ctx, `INSERT INTO recipe_targets (recipe_id, target_id, template, since) VALUES (?, ?, ?, ?)
				ON CONFLICT (recipe_id, target_id) DO UPDATE SET template = excluded.template`,
				r.ID, t.ID, string(t.Template), ms(now)); err != nil {
				return err
			}
		}
		return nil
	})
}

// Pause reports whether the recipe was running.
func (s *Store) Pause(ctx context.Context, recipeID int64, reason text.Message) (bool, error) {
	return changed(s.db.ExecContext(ctx, "UPDATE recipes SET paused = 1, pause_reason = ? WHERE id = ? AND paused = 0", reason.Encode(), recipeID))
}

func (s *Store) Resume(ctx context.Context, recipeID int64, now time.Time) error {
	_, err := s.db.ExecContext(ctx, "UPDATE recipes SET paused = 0, pause_reason = '', burst_since = ? WHERE id = ?", ms(now), recipeID)
	return err
}

// RemoveRecipe keeps the history, so another recipe never publishes the same item on the same target again.
func (s *Store) RemoveRecipe(ctx context.Context, recipeID int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET state = 'cancelled', note = ?
			WHERE recipe_id = ? AND state = 'pending'`, text.New("the recipe was removed").Encode(), recipeID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM recipes WHERE id = ?", recipeID)
		return err
	})
}

// ---------- deliveries ----------

type State string

const (
	Pending   State = "pending"
	Sending   State = "sending"
	Sent      State = "sent"
	DryRun    State = "dry-run"
	Doubtful  State = "doubtful"
	Failed    State = "failed"
	Cancelled State = "cancelled"
	Expired   State = "expired"
)

// Delivery is one item for one target.
type Delivery struct {
	ID          int64
	State       State
	Manual      bool // asked for by a person, so its age does not matter
	Attempts    int
	DueAt       time.Time
	SentAt      time.Time
	RemoteURL   string
	Note        text.Message
	RecipeID    int64
	SourceID    int64
	TargetID    int64
	TargetName  string
	TargetKind  string
	ExternalID  string
	Title       string
	PublishedAt time.Time
}

const deliveryQuery = `SELECT d.id, d.state, d.manual, d.attempts, d.due_at, coalesce(d.sent_at, 0), d.remote_url, d.note,
	coalesce(d.recipe_id, 0), i.source_id, d.target_id, c.name, c.kind, i.external_id, i.title, i.published_at
	FROM deliveries d JOIN items i ON i.id = d.item_id JOIN connections c ON c.id = d.target_id `

func scanDelivery(row interface{ Scan(...any) error }) (d Delivery, err error) {
	var due, sent, published int64
	var note string
	err = row.Scan(&d.ID, &d.State, &d.Manual, &d.Attempts, &due, &sent, &d.RemoteURL, &note,
		&d.RecipeID, &d.SourceID, &d.TargetID, &d.TargetName, &d.TargetKind, &d.ExternalID, &d.Title, &published)
	d.Note = text.Decode(note)
	d.DueAt, d.SentAt, d.PublishedAt = at(due), at(sent), at(published)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return d, err
}

// Deliveries returns the newest first. An empty state means all of them, and before continues an earlier page.
func (s *Store) Deliveries(ctx context.Context, state State, before int64, limit int) ([]Delivery, error) {
	if before <= 0 {
		before = 1 << 62
	}
	return list(ctx, s.db, scanDelivery, deliveryQuery+"WHERE d.id < ? AND (? = '' OR d.state = ?) ORDER BY d.id DESC LIMIT ?",
		before, string(state), string(state), limit)
}

func (s *Store) DeliveriesIn(ctx context.Context, state State) ([]Delivery, error) {
	return list(ctx, s.db, scanDelivery, deliveryQuery+"WHERE d.state = ? ORDER BY d.due_at, d.id", string(state))
}

func (s *Store) Delivery(ctx context.Context, id int64) (Delivery, error) {
	return scanDelivery(s.db.QueryRowContext(ctx, deliveryQuery+"WHERE d.id = ?", id))
}

// NextDue returns the next delivery to publish, or ErrNotFound. A paused recipe keeps its own waiting.
func (s *Store) NextDue(ctx context.Context, now time.Time) (Delivery, error) {
	return scanDelivery(s.db.QueryRowContext(ctx, deliveryQuery+`JOIN recipes r ON r.id = d.recipe_id
		WHERE d.state = 'pending' AND d.due_at <= ? AND r.paused = 0 ORDER BY d.due_at, i.published_at, d.id LIMIT 1`, ms(now)))
}

// ---------- items ----------

// saveItem adds an item or corrects it. Its date stays the first one, so a correction does not make it new.
func saveItem(ctx context.Context, tx *sql.Tx, sourceID int64, item source.Item) (id int64, err error) {
	data, err := json.Marshal(item)
	if err != nil {
		return 0, err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO items (source_id, external_id, title, url, published_at, data) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (source_id, external_id) DO UPDATE SET title = excluded.title, url = excluded.url, data = excluded.data RETURNING id`,
		sourceID, item.ExternalID, item.Title, item.URL, ms(item.PublishedAt), string(data)).Scan(&id)
	return id, err
}

// SaveItem keeps an item that arrived by itself, before any recipe looks at it.
func (s *Store) SaveItem(ctx context.Context, sourceID int64, item source.Item) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		_, err := saveItem(ctx, tx, sourceID, item)
		return err
	})
}

const itemQuery = "SELECT external_id, title, url, published_at, data FROM items WHERE source_id = ? "

func scanItem(row interface{ Scan(...any) error }) (item source.Item, err error) {
	var id, title, url, data string
	var published int64
	if err = row.Scan(&id, &title, &url, &published, &data); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrNotFound
		}
		return item, err
	}
	if data != "" { // the items of the first versions have none
		if err = json.Unmarshal([]byte(data), &item); err != nil {
			return item, err
		}
	}
	item.ExternalID, item.Title, item.URL, item.PublishedAt = id, title, url, at(published)
	return item, nil
}

// Item is one as it was last saved.
func (s *Store) Item(ctx context.Context, sourceID int64, externalID string) (source.Item, error) {
	return scanItem(s.db.QueryRowContext(ctx, itemQuery+"AND external_id = ?", sourceID, externalID))
}

func (s *Store) ItemsSince(ctx context.Context, sourceID int64, since time.Time) ([]source.Item, error) {
	return list(ctx, s.db, scanItem, itemQuery+"AND published_at > ? ORDER BY published_at, id LIMIT 200", sourceID, ms(since))
}

func (s *Store) LatestItem(ctx context.Context, sourceID int64) (source.Item, error) {
	return scanItem(s.db.QueryRowContext(ctx, itemQuery+"ORDER BY published_at DESC, id DESC LIMIT 1", sourceID))
}

// Enqueue saves an item and creates its deliveries for a recipe. The table allows one per item and target,
// whatever the recipe, so calling it again adds nothing. It returns the new ones.
func (s *Store) Enqueue(ctx context.Context, r Recipe, item source.Item, manual bool, now, due time.Time) ([]Delivery, error) {
	var out []Delivery
	err := s.tx(ctx, func(tx *sql.Tx) error {
		itemID, err := saveItem(ctx, tx, r.SourceID, item)
		if err != nil {
			return err
		}
		for _, t := range r.Targets {
			res, err := tx.ExecContext(ctx, `INSERT INTO deliveries (item_id, target_id, recipe_id, state, manual, due_at, created_at)
				VALUES (?, ?, ?, 'pending', ?, ?, ?) ON CONFLICT (item_id, target_id) DO NOTHING`,
				itemID, t.ID, r.ID, manual, ms(due), ms(now))
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				continue
			}
			id, err := res.LastInsertId()
			if err != nil {
				return err
			}
			d, err := scanDelivery(tx.QueryRowContext(ctx, deliveryQuery+"WHERE d.id = ?", id))
			if err != nil {
				return err
			}
			out = append(out, d)
		}
		return nil
	})
	return out, err
}

// move is the only way a delivery changes state. It reports whether the delivery was in the state it leaves.
func (s *Store) move(ctx context.Context, id int64, from State, set string, args ...any) (bool, error) {
	args = append(args, id, string(from))
	return changed(s.db.ExecContext(ctx, "UPDATE deliveries SET "+set+" WHERE id = ? AND state = ?", args...))
}

// StartSending is saved before the request leaves. If the service dies after it, the delivery is doubtful.
func (s *Store) StartSending(ctx context.Context, id int64) (bool, error) {
	return s.move(ctx, id, Pending, "state = 'sending', attempts = attempts + 1, note = ''")
}

func (s *Store) FinishSent(ctx context.Context, id int64, now time.Time, remoteURL string) (bool, error) {
	return s.move(ctx, id, Sending, "state = 'sent', sent_at = ?, remote_url = ?", ms(now), remoteURL)
}

// Finish ends a delivery that is in from.
func (s *Store) Finish(ctx context.Context, id int64, from, to State, note text.Message) (bool, error) {
	return s.move(ctx, id, from, "state = ?, note = ?", string(to), note.Encode())
}

// Postpone leaves a delivery waiting until due.
func (s *Store) Postpone(ctx context.Context, id int64, from State, due time.Time, note text.Message) (bool, error) {
	return s.move(ctx, id, from, "state = 'pending', due_at = ?, note = ?", ms(due), note.Encode())
}

// Requeue is a person's order to publish something that had ended without being published.
func (s *Store) Requeue(ctx context.Context, d Delivery, now time.Time) (bool, error) {
	return s.move(ctx, d.ID, d.State, "state = 'pending', manual = 1, attempts = 0, note = '', due_at = ?", ms(now))
}

// SettleSent is a person's word that a doubtful delivery was published.
func (s *Store) SettleSent(ctx context.Context, id int64, now time.Time) (bool, error) {
	return s.move(ctx, id, Doubtful, "state = 'sent', sent_at = ?, note = ?", ms(now), text.New("checked by hand").Encode())
}

func (s *Store) CancelPending(ctx context.Context, recipeID int64, note text.Message) (int64, error) {
	res, err := s.db.ExecContext(ctx, "UPDATE deliveries SET state = 'cancelled', note = ? WHERE recipe_id = ? AND state = 'pending'", note.Encode(), recipeID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) CountPending(ctx context.Context, recipeID int64) (n int, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM deliveries WHERE recipe_id = ? AND state = 'pending'", recipeID).Scan(&n)
	return n, err
}

// CountQueued counts the items a recipe queued by itself since a moment.
func (s *Store) CountQueued(ctx context.Context, recipeID int64, since time.Time) (n int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT count(DISTINCT item_id) FROM deliveries
		WHERE recipe_id = ? AND manual = 0 AND created_at >= ?`, recipeID, ms(since)).Scan(&n)
	return n, err
}

// CountPublished counts the other items a recipe published by itself since a moment.
func (s *Store) CountPublished(ctx context.Context, d Delivery, since time.Time) (n int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT count(DISTINCT item_id) FROM deliveries WHERE recipe_id = ? AND manual = 0
		AND state = 'sent' AND sent_at >= ? AND item_id <> (SELECT item_id FROM deliveries WHERE id = ?)`,
		d.RecipeID, ms(since), d.ID).Scan(&n)
	return n, err
}

// SentTo returns when each publication on a target since a moment was made, oldest first.
func (s *Store) SentTo(ctx context.Context, targetID int64, since time.Time) ([]time.Time, error) {
	return list(ctx, s.db, func(row interface{ Scan(...any) error }) (time.Time, error) {
		var t int64
		err := row.Scan(&t)
		return at(t), err
	}, "SELECT sent_at FROM deliveries WHERE target_id = ? AND state = 'sent' AND sent_at >= ? ORDER BY sent_at", targetID, ms(since))
}

// ---------- access to the panel ----------

// AddLink saves the hash of a link that opens the panel once.
func (s *Store) AddLink(ctx context.Context, hash []byte, expires time.Time) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO sessions (hash, kind, expires_at) VALUES (?, 'link', ?)", hash, ms(expires))
	return err
}

// UseLink trades a link for a session. It reports whether the link was good, and nobody can use it again.
func (s *Store) UseLink(ctx context.Context, link, session []byte, now, expires time.Time) (ok bool, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", ms(now)); err != nil {
			return err
		}
		if ok, err = changed(tx.ExecContext(ctx, "DELETE FROM sessions WHERE hash = ? AND kind = 'link'", link)); err != nil || !ok {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO sessions (hash, kind, expires_at) VALUES (?, 'session', ?)", session, ms(expires))
		return err
	})
	return ok && err == nil, err
}

func (s *Store) ValidSession(ctx context.Context, hash []byte, now time.Time) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM sessions WHERE hash = ? AND kind = 'session' AND expires_at > ?", hash, ms(now)).Scan(&n)
	return n == 1, err
}

func (s *Store) EndSession(ctx context.Context, hash []byte) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE hash = ?", hash)
	return err
}

// ---------- notices ----------

type Notice struct {
	ID        int64
	CreatedAt time.Time
	Text      text.Message
}

func scanNotice(row interface{ Scan(...any) error }) (n Notice, err error) {
	var created int64
	var body string
	err = row.Scan(&n.ID, &created, &body)
	n.CreatedAt, n.Text = at(created), text.Decode(body)
	return n, err
}

func (s *Store) AddNotice(ctx context.Context, notice text.Message) error {
	now := time.Now()
	if _, err := s.db.ExecContext(ctx, "DELETE FROM notices WHERE created_at < ?", ms(now.AddDate(0, 0, -90))); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO notices (created_at, text) VALUES (?, ?)", ms(now), notice.Encode())
	return err
}

func (s *Store) Notices(ctx context.Context, limit int) ([]Notice, error) {
	return list(ctx, s.db, scanNotice, "SELECT id, created_at, text FROM notices ORDER BY id DESC LIMIT ?", limit)
}

func (s *Store) UnalertedNotices(ctx context.Context, limit int) ([]Notice, error) {
	return list(ctx, s.db, scanNotice, "SELECT id, created_at, text FROM notices WHERE alerted = 0 ORDER BY id LIMIT ?", limit)
}

// SetAlerted marks the notices up to id.
func (s *Store) SetAlerted(ctx context.Context, upTo int64) error {
	_, err := s.db.ExecContext(ctx, "UPDATE notices SET alerted = 1 WHERE id <= ? AND alerted = 0", upTo)
	return err
}

// ---------- helpers ----------

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// list reads every row before it returns, because there is a single connection.
func list[T any](ctx context.Context, q querier, scan func(interface{ Scan(...any) error }) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func changed(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func ms(t time.Time) int64 { return t.UnixMilli() }

func at(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v).UTC()
}
