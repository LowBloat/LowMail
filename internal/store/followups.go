package store

import (
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/store/sqlite"
)

const followUpSchema = `
CREATE TABLE IF NOT EXISTS followups (
    owner TEXT NOT NULL,
    id TEXT NOT NULL,
    kind TEXT NOT NULL,
    message_id TEXT,
    folder TEXT NOT NULL,
    uid INTEGER NOT NULL,
    subject TEXT NOT NULL,
    people TEXT NOT NULL,
    sent_at INTEGER NOT NULL,
    due_at INTEGER NOT NULL,
    retry_at INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL,
    claimed_at INTEGER,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (owner, id)
);
`

// FollowUpState of a reminder.
type FollowUpState string

const (
	FollowUpWaiting FollowUpState = "waiting"
	// FollowUpChecking: claimed by a client that is checking it now.
	FollowUpChecking FollowUpState = "checking"
	// FollowUpDue: shown in the Follow up list.
	FollowUpDue FollowUpState = "due"
)

// FollowUpRecord is a follow-up reminder.
type FollowUpRecord struct {
	ID   string
	Kind model.FollowUpKind
	// MessageID without angle brackets.
	MessageID *string
	// Folder and UID are where the message is; "" and 0 when unknown (no copy
	// in Sent).
	Folder  string
	UID     uint32
	Subject string
	// People are the recipients of a sent message, the sender of another.
	People []model.Address
	// SentAt is when the message was sent (or dated), in milliseconds since
	// the epoch.
	SentAt    int64
	DueAt     int64
	State     FollowUpState
	CreatedAt int64
}

const followUpColumns = "id, kind, message_id, folder, uid, subject, people, sent_at, due_at, state, created_at"

func readFollowUp(r sqlite.Row) FollowUpRecord {
	record := FollowUpRecord{
		ID: r.Text(0), Kind: model.FollowUpKind(r.Text(1)), MessageID: r.TextPtr(2), Folder: r.Text(3), UID: r.Uint32(4),
		Subject: r.Text(5), SentAt: r.Int64(7), DueAt: r.Int64(8), State: FollowUpState(r.Text(9)), CreatedAt: r.Int64(10),
	}
	record.People, _ = sqlite.Decode[[]model.Address](r.Text(6))
	if record.Kind != model.FollowUpNoReply {
		record.Kind = model.FollowUpRemind
	}
	if record.State != FollowUpChecking && record.State != FollowUpDue {
		record.State = FollowUpWaiting
	}
	return record
}

// AddFollowUp keeps a reminder, removing the ones it replaces (ids).
func (s *Store) AddFollowUp(owner string, record *FollowUpRecord, replaces []string) error {
	people, err := sqlite.Encode(record.People)
	if err != nil {
		return err
	}
	return s.tx(func(c *sqlite.Conn) error {
		for _, id := range replaces {
			if _, err := c.Exec("DELETE FROM followups WHERE owner = ?1 AND id = ?2", owner, id); err != nil {
				return err
			}
		}
		_, err := c.Exec(`INSERT INTO followups (owner, id, kind, message_id, folder, uid, subject, people, sent_at, due_at, retry_at, state, created_at)
			VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, 0, ?11, ?12)`,
			owner, record.ID, string(record.Kind), record.MessageID, record.Folder, record.UID, record.Subject, people,
			record.SentAt, record.DueAt, string(record.State), record.CreatedAt)
		return err
	})
}

// FollowUps is every reminder of an owner: the due ones first, then by time.
func (s *Store) FollowUps(owner string) ([]FollowUpRecord, error) {
	return s.all(readFollowUp, "SELECT "+followUpColumns+` FROM followups WHERE owner = ?1
		ORDER BY state = 'due' DESC, due_at, created_at`, owner)
}

// FollowUp is a reminder by id; nil when it is gone.
func (s *Store) FollowUp(owner, id string) (*FollowUpRecord, error) {
	record, ok, err := s.first(readFollowUp, "SELECT "+followUpColumns+" FROM followups WHERE owner = ?1 AND id = ?2", owner, id)
	if err != nil || !ok {
		return nil, err
	}
	return &record, nil
}

// DeleteFollowUp removes a reminder; false when it was gone.
func (s *Store) DeleteFollowUp(owner, id string) (bool, error) {
	n, err := s.exec("DELETE FROM followups WHERE owner = ?1 AND id = ?2", owner, id)
	return n > 0, err
}

// RescheduleFollowUp gives a reminder a new time: it waits again. False when
// it is gone.
func (s *Store) RescheduleFollowUp(owner, id string, dueAt int64) (bool, error) {
	n, err := s.exec("UPDATE followups SET due_at = ?3, retry_at = 0, state = 'waiting', claimed_at = NULL WHERE owner = ?1 AND id = ?2",
		owner, id, dueAt)
	return n > 0, err
}

// ClaimDueFollowUps are the reminders due at now, claimed for the caller (one
// client only handles each).
func (s *Store) ClaimDueFollowUps(owner string, now int64) (due []FollowUpRecord, err error) {
	err = s.tx(func(c *sqlite.Conn) error {
		due, err = c.All(readFollowUp, "SELECT "+followUpColumns+` FROM followups
			WHERE owner = ?1 AND state = 'waiting' AND max(due_at, retry_at) <= ?2 ORDER BY due_at`, owner, now)
		if err != nil {
			return err
		}
		for _, r := range due {
			if _, err := c.Exec("UPDATE followups SET state = 'checking', claimed_at = ?3 WHERE owner = ?1 AND id = ?2", owner, r.ID, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return due, nil
}

// FollowUpRetry records that the check could not reach the server: try again
// at at.
func (s *Store) FollowUpRetry(owner, id string, at int64) error {
	_, err := s.exec("UPDATE followups SET state = 'waiting', retry_at = ?3, claimed_at = NULL WHERE owner = ?1 AND id = ?2", owner, id, at)
	return err
}

// FollowUpDue puts the reminder in the Follow up list.
func (s *Store) FollowUpDue(owner, id string) error {
	_, err := s.exec("UPDATE followups SET state = 'due', claimed_at = NULL WHERE owner = ?1 AND id = ?2", owner, id)
	return err
}

// MoveFollowUp records where the message is now.
func (s *Store) MoveFollowUp(owner, id, folder string, uid uint32) error {
	_, err := s.exec("UPDATE followups SET folder = ?3, uid = ?4 WHERE owner = ?1 AND id = ?2", owner, id, folder, uid)
	return err
}

// RecoverFollowUps makes checks claimed by a client that stopped half-way
// wait again, and returns how many there were.
func (s *Store) RecoverFollowUps(owner string, now int64) (int, error) {
	n, err := s.exec("UPDATE followups SET state = 'waiting', claimed_at = NULL WHERE owner = ?1 AND state = 'checking' AND claimed_at < ?2",
		owner, now-StaleClaimMs)
	return int(n), err
}

// NextFollowUp is when the next reminder is due; false when none waits.
func (s *Store) NextFollowUp(owner string) (int64, bool, error) {
	return s.next("SELECT min(max(due_at, retry_at)) FROM followups WHERE owner = ?1 AND state = 'waiting'", owner)
}
