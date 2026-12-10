// Package messages is the store of the messages the team's sessions send each other between the machines of the
// cluster (team comment, over P2P): one SQLite database per machine, which keeps the sender's copy of each
// message written here and the recipient's copy of each one that reached this machine.
package messages

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite" // the database/sql driver "sqlite", pure Go
)

// Message is one message between two sessions of the team, about an issue of a repository.
type Message struct {
	ID        string `json:"id"`
	Repo      string `json:"repo"`      // <owner>/<name>
	Issue     string `json:"issue"`     // the issue it is about, the thread of a pull request
	Sender    string `json:"sender"`    // its sender's address: "dev #42", "review #42", "qa #42", "tech lead"
	Recipient string `json:"recipient"` // its recipient's address, alike
	FYI       bool   `json:"fyi,omitempty"`
	Body      string `json:"body"`
	Created   int64  `json:"created"`             // when it was written (epoch seconds)
	Delivered int64  `json:"delivered,omitempty"` // the sender's copy: when it reached its last machine; the recipient's: when it arrived; 0 while not
}

// Link is how a message is named where a GitHub comment has its link (the wake line, team mentions): the command
// that reads it whole, and its id.
func (m Message) Link() string { return "team messages " + m.Issue + " · " + m.ID }

// FirstLine is the message's first line with something on it.
func (m Message) FirstLine() string {
	for l := range strings.SplitSeq(strings.ReplaceAll(m.Body, "\r", ""), "\n") {
		if strings.TrimSpace(l) != "" {
			return l
		}
	}
	return ""
}

// NewID is a new message's id: 12 hexadecimal digits, random.
func NewID() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// The database: the messages, and the machines each message written here goes to (deliveries: one row per
// machine and message, its at set once that machine acknowledged it).
const schema = `
CREATE TABLE IF NOT EXISTS messages (
	id         TEXT PRIMARY KEY,
	repository TEXT NOT NULL,
	issue      TEXT NOT NULL,
	sender     TEXT NOT NULL,
	recipient  TEXT NOT NULL,
	fyi        INTEGER NOT NULL DEFAULT 0,
	body       TEXT NOT NULL,
	created    INTEGER NOT NULL,
	delivered  INTEGER
);
CREATE INDEX IF NOT EXISTS messages_by_issue ON messages (repository, issue);
CREATE TABLE IF NOT EXISTS deliveries (
	id   TEXT NOT NULL REFERENCES messages (id) ON DELETE CASCADE,
	peer TEXT NOT NULL,
	at   INTEGER,
	PRIMARY KEY (id, peer)
);`

// Store is this machine's database of messages. The team commands and the daemon open it at once: SQLite in WAL
// mode lets them, each write waiting for the other's.
type Store struct {
	db *sql.DB
}

// Path is the database of this machine: messages.db in the team's state folder.
func Path(teamState string) string { return filepath.Join(teamState, "messages.db") }

// Open opens the database at that path, made the first time, readable by the user alone.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Add keeps the sender's copy of a message written on this machine, not delivered yet.
func (s *Store) Add(m Message) error {
	_, err := s.db.Exec(`INSERT INTO messages (id, repository, issue, sender, recipient, fyi, body, created, delivered)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL)`, m.ID, m.Repo, m.Issue, m.Sender, m.Recipient, m.FYI, m.Body, m.Created)
	return err
}

// Receive keeps the recipient's copy of a message that reached this machine at that time. fresh is false when
// this machine already had it: sent again, its acknowledgment lost; or written here.
func (s *Store) Receive(m Message, at int64) (fresh bool, err error) {
	res, err := s.db.Exec(`INSERT OR IGNORE INTO messages (id, repository, issue, sender, recipient, fyi, body, created, delivered)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, m.ID, m.Repo, m.Issue, m.Sender, m.Recipient, m.FYI, m.Body, m.Created, at)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

const columns = `id, repository, issue, sender, recipient, fyi, body, created, COALESCE(delivered, 0)`

func scan(rows *sql.Rows) ([]Message, error) {
	defer func() { _ = rows.Close() }() // read whole, or the error below says why not
	var out []Message
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.Repo, &m.Issue, &m.Sender, &m.Recipient, &m.FYI, &m.Body, &m.Created, &m.Delivered); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Get is the message with that id; false when this machine does not have it.
func (s *Store) Get(id string) (Message, bool, error) {
	rows, err := s.db.Query(`SELECT `+columns+` FROM messages WHERE id = ?`, id)
	if err != nil {
		return Message{}, false, err
	}
	all, err := scan(rows)
	if err != nil || len(all) == 0 {
		return Message{}, false, err
	}
	return all[0], true, nil
}

// Pending are the messages written here not delivered yet, oldest first.
func (s *Store) Pending() ([]Message, error) {
	rows, err := s.db.Query(`SELECT ` + columns + ` FROM messages WHERE delivered IS NULL ORDER BY created, rowid`)
	if err != nil {
		return nil, err
	}
	return scan(rows)
}

// Of are the messages of a repository's issue this machine has, in the order they were written.
func (s *Store) Of(repo, issue string) ([]Message, error) {
	rows, err := s.db.Query(`SELECT `+columns+` FROM messages WHERE repository = ? AND issue = ? ORDER BY created, rowid`, repo, issue)
	if err != nil {
		return nil, err
	}
	return scan(rows)
}

// With are the messages of a repository this machine has that the address sent or received, written at or after
// since (epoch seconds), in the order they were written.
func (s *Store) With(repo, address string, since int64) ([]Message, error) {
	rows, err := s.db.Query(`SELECT `+columns+` FROM messages WHERE repository = ? AND (sender = ? OR recipient = ?) AND created >= ?
		ORDER BY created, rowid`, repo, address, address, since)
	if err != nil {
		return nil, err
	}
	return scan(rows)
}

// Targets are the machines a message written here goes to, by peer ID: when each acknowledged it, 0 while it
// has not. None while the message has not been routed.
func (s *Store) Targets(id string) (map[string]int64, error) {
	rows, err := s.db.Query(`SELECT peer, COALESCE(at, 0) FROM deliveries WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // read whole, or the error below says why not
	out := map[string]int64{}
	for rows.Next() {
		var peer string
		var at int64
		if err := rows.Scan(&peer, &at); err != nil {
			return nil, err
		}
		out[peer] = at
	}
	return out, rows.Err()
}

// Route sets the machines a message written here goes to, by peer ID: once, the first time a machine has its
// recipient.
func (s *Store) Route(id string, peers []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	for _, p := range peers {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO deliveries (id, peer, at) VALUES (?, ?, NULL)`, id, p); err != nil {
			return errors.Join(err, tx.Rollback())
		}
	}
	return tx.Commit()
}

// Reached records that the machine acknowledged the message at that time; once every machine it goes to has, the
// message is delivered (done).
func (s *Store) Reached(id, peer string, at int64) (done bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE deliveries SET at = ? WHERE id = ? AND peer = ? AND at IS NULL`, at, id, peer); err != nil {
		return false, errors.Join(err, tx.Rollback())
	}
	var all, left int
	if err := tx.QueryRow(`SELECT COUNT(*), COUNT(*) - COUNT(at) FROM deliveries WHERE id = ?`, id).Scan(&all, &left); err != nil {
		return false, errors.Join(err, tx.Rollback())
	}
	done = all > 0 && left == 0
	if done {
		if _, err := tx.Exec(`UPDATE messages SET delivered = ? WHERE id = ? AND delivered IS NULL`, at, id); err != nil {
			return false, errors.Join(err, tx.Rollback())
		}
	}
	return done, tx.Commit()
}

// Drop takes out a message nobody can receive any longer, with its deliveries.
func (s *Store) Drop(id string) error {
	_, err := s.db.Exec(`DELETE FROM messages WHERE id = ?`, id)
	return err
}
