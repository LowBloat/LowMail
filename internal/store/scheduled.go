package store

import (
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/store/sqlite"
)

// ScheduledState of a message scheduled to be sent.
type ScheduledState string

const (
	ScheduledWaiting ScheduledState = "waiting"
	// ScheduledSending: claimed by a client that is sending it now.
	ScheduledSending ScheduledState = "sending"
	ScheduledFailed  ScheduledState = "failed"
)

// ScheduledRecord is a message scheduled to be sent. The bytes of its files
// are kept apart, in the order of Draft.Attachments.
type ScheduledRecord struct {
	ID     string
	SendAt int64
	// RetryAt is the next try after a failure that may pass (the server
	// could not be reached); 0 otherwise.
	RetryAt  int64
	Attempts uint32
	State    ScheduledState
	SaveCopy bool
	Draft    model.Draft
	Error    *apperr.Error
}

const scheduledColumns = "id, send_at, retry_at, attempts, state, save_copy, draft, error"

// readScheduled reads scheduledColumns; nil when the draft cannot be decoded.
func readScheduled(r sqlite.Row) *ScheduledRecord {
	draft, ok := sqlite.Decode[model.Draft](r.Text(6))
	if !ok {
		return nil
	}
	record := &ScheduledRecord{
		ID: r.Text(0), SendAt: r.Int64(1), RetryAt: r.Int64(2), Attempts: r.Uint32(3),
		State: ScheduledState(r.Text(4)), SaveCopy: r.Bool(5), Draft: draft,
	}
	if record.State != ScheduledWaiting && record.State != ScheduledSending {
		record.State = ScheduledFailed
	}
	if e, ok := sqlite.Decode[apperr.Error](r.Text(7)); ok {
		record.Error = &e
	}
	return record
}

// AddScheduled keeps a scheduled message and the bytes of its files.
// RetryAt, Attempts and Error of a new record are not kept.
func (s *Store) AddScheduled(owner string, record *ScheduledRecord, files [][]byte) error {
	draft, err := sqlite.Encode(record.Draft)
	if err != nil {
		return err
	}
	return s.tx(func(c *sqlite.Conn) error {
		if _, err := c.Exec(`INSERT INTO scheduled (owner, id, send_at, retry_at, attempts, state, save_copy, draft, error, created_at)
			VALUES (?1, ?2, ?3, 0, 0, ?4, ?5, ?6, NULL, ?7)`,
			owner, record.ID, record.SendAt, string(record.State), record.SaveCopy, draft, nowMs()); err != nil {
			return err
		}
		for i, data := range files {
			if _, err := c.Exec("INSERT INTO scheduled_files (owner, id, idx, data) VALUES (?1, ?2, ?3, ?4)",
				owner, record.ID, i, data); err != nil {
				return err
			}
		}
		return nil
	})
}

// Scheduled messages of an owner, the next to go first.
func (s *Store) Scheduled(owner string) ([]ScheduledRecord, error) {
	rows, err := s.all(readScheduled, "SELECT "+scheduledColumns+" FROM scheduled WHERE owner = ?1 ORDER BY send_at, created_at", owner)
	return present(rows), err
}

func scheduled(c *sqlite.Conn, owner, id string) (*ScheduledRecord, error) {
	record, _, err := c.First(readScheduled, "SELECT "+scheduledColumns+" FROM scheduled WHERE owner = ?1 AND id = ?2", owner, id)
	return record, err
}

func scheduledFiles(c *sqlite.Conn, owner, id string) ([][]byte, error) {
	return c.All(func(r sqlite.Row) []byte { return r.Blob(0) },
		"SELECT data FROM scheduled_files WHERE owner = ?1 AND id = ?2 ORDER BY idx", owner, id)
}

// ScheduledFiles is the bytes of a scheduled message's files, in order.
func (s *Store) ScheduledFiles(owner, id string) (files [][]byte, err error) {
	err = s.do(func(c *sqlite.Conn) error {
		files, err = scheduledFiles(c, owner, id)
		return err
	})
	return files, err
}

// DueScheduled lists the ids of the waiting messages due at now.
func (s *Store) DueScheduled(owner string, now int64) ([]string, error) {
	return s.all(sqlite.Text, `SELECT id FROM scheduled
		WHERE owner = ?1 AND state = 'waiting' AND max(send_at, retry_at) <= ?2 ORDER BY send_at`, owner, now)
}

// next reads the earliest time of a query of one min(); false when nothing
// waits.
func (s *Store) next(sql, owner string) (int64, bool, error) {
	at, _, err := s.first(func(r sqlite.Row) *int64 { return r.Int64Ptr(0) }, sql, owner)
	if err != nil || at == nil {
		return 0, false, err
	}
	return *at, true, nil
}

// NextScheduled is when the next waiting message is due; false when none
// waits.
func (s *Store) NextScheduled(owner string) (int64, bool, error) {
	return s.next("SELECT min(max(send_at, retry_at)) FROM scheduled WHERE owner = ?1 AND state = 'waiting'", owner)
}

// ClaimScheduled marks a due waiting message as being sent by the caller.
// Only one caller gets it, whatever the number of clients (web sessions) of
// the same owner looking at the same time; the others get nil.
func (s *Store) ClaimScheduled(owner, id string, now int64) (record *ScheduledRecord, err error) {
	err = s.tx(func(c *sqlite.Conn) error {
		changed, err := c.Exec(`UPDATE scheduled SET state = 'sending', claimed_at = ?3
			WHERE owner = ?1 AND id = ?2 AND state = 'waiting' AND max(send_at, retry_at) <= ?3`, owner, id, now)
		if err != nil || changed == 0 {
			return err
		}
		record, err = scheduled(c, owner, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return record, nil
}

func deleteScheduled(c *sqlite.Conn, owner, id string) error {
	if _, err := c.Exec("DELETE FROM scheduled WHERE owner = ?1 AND id = ?2", owner, id); err != nil {
		return err
	}
	_, err := c.Exec("DELETE FROM scheduled_files WHERE owner = ?1 AND id = ?2", owner, id)
	return err
}

// DeleteScheduled forgets a scheduled message and its files (sent).
func (s *Store) DeleteScheduled(owner, id string) error {
	return s.tx(func(c *sqlite.Conn) error { return deleteScheduled(c, owner, id) })
}

// FailScheduled records a send that did not work: tried again at retryAt, or
// failed for good when that is nil.
func (s *Store) FailScheduled(owner, id string, cause error, retryAt *int64) error {
	text, err := sqlite.Encode(apperr.From(cause))
	if err != nil {
		return err
	}
	if retryAt != nil {
		_, err = s.exec(`UPDATE scheduled SET state = 'waiting', retry_at = ?3, attempts = attempts + 1, error = ?4, claimed_at = NULL
			WHERE owner = ?1 AND id = ?2`, owner, id, *retryAt, text)
	} else {
		_, err = s.exec(`UPDATE scheduled SET state = 'failed', attempts = attempts + 1, error = ?3, claimed_at = NULL
			WHERE owner = ?1 AND id = ?2`, owner, id, text)
	}
	return err
}

// TakeScheduled takes a scheduled message back (cancel): its record and
// files, now deleted. A message being sent stays.
func (s *Store) TakeScheduled(owner, id string) (*ScheduledRecord, [][]byte, error) {
	var record *ScheduledRecord
	var files [][]byte
	err := s.tx(func(c *sqlite.Conn) (err error) {
		if record, err = scheduled(c, owner, id); err != nil {
			return err
		}
		if record == nil {
			return apperr.NewNotFound("The message was already sent.")
		}
		if record.State == ScheduledSending {
			return apperr.NewInvalid("The message is being sent.")
		}
		if files, err = scheduledFiles(c, owner, id); err != nil {
			return err
		}
		return deleteScheduled(c, owner, id)
	})
	if err != nil {
		return nil, nil, err
	}
	return record, files, nil
}

// Reschedule changes when a waiting or failed message goes out (a failed one
// waits again). It returns the message as it waits now: read afterwards, it
// could be gone, since one that is due goes out at once.
func (s *Store) Reschedule(owner, id string, sendAt int64) (record *ScheduledRecord, err error) {
	err = s.tx(func(c *sqlite.Conn) error {
		changed, err := c.Exec(`UPDATE scheduled SET send_at = ?3, state = 'waiting', retry_at = 0, attempts = 0, error = NULL
			WHERE owner = ?1 AND id = ?2 AND state != 'sending'`, owner, id, sendAt)
		if err != nil {
			return err
		}
		if record, err = scheduled(c, owner, id); err != nil {
			return err
		}
		if record == nil {
			return apperr.NewNotFound("The message was already sent.")
		}
		if changed == 0 {
			return apperr.NewInvalid("The message is being sent.")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return record, nil
}

// RecoverScheduled turns sends claimed by a client that stopped half-way (a
// crash) into failures with cause: they may or may not have gone out, so the
// user decides. It returns how many there were.
func (s *Store) RecoverScheduled(owner string, now int64, cause error) (int, error) {
	text, err := sqlite.Encode(apperr.From(cause))
	if err != nil {
		return 0, err
	}
	n, err := s.exec(`UPDATE scheduled SET state = 'failed', error = ?3, claimed_at = NULL
		WHERE owner = ?1 AND state = 'sending' AND claimed_at < ?2`, owner, now-StaleClaimMs, text)
	return int(n), err
}

// OwnersWithTimers are the owners with scheduled messages waiting, snoozed
// messages or follow-up reminders waiting, so the desktop signs them in at
// startup.
func (s *Store) OwnersWithTimers() ([]string, error) {
	return s.all(sqlite.Text, `SELECT owner FROM scheduled WHERE state = 'waiting'
		UNION SELECT owner FROM snoozed WHERE state IN ('snoozed', 'waking')
		UNION SELECT owner FROM followups WHERE state IN ('waiting', 'checking')`)
}
