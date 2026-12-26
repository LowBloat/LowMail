package store

import "github.com/LowBloat/LowMail/internal/store/sqlite"

// SnoozeState of a snoozed message.
type SnoozeState string

const (
	Snoozed SnoozeState = "snoozed"
	// SnoozeWaking: claimed by a client that is moving it back now.
	SnoozeWaking SnoozeState = "waking"
	// SnoozeBack: back in its folder, shown on top until read.
	SnoozeBack SnoozeState = "back"
)

// SnoozeRecord is a snoozed message.
type SnoozeRecord struct {
	ID        string
	MessageID *string
	// Folder is where the message is: the Snoozed folder, or its folder once
	// back.
	Folder string
	UID    uint32
	// Origin is where it goes back to.
	Origin string
	WakeAt int64
	State  SnoozeState
}

const snoozeColumns = "id, message_id, folder, uid, origin, wake_at, state"

func readSnooze(r sqlite.Row) SnoozeRecord {
	record := SnoozeRecord{
		ID: r.Text(0), MessageID: r.TextPtr(1), Folder: r.Text(2), UID: r.Uint32(3), Origin: r.Text(4),
		WakeAt: r.Int64(5), State: SnoozeState(r.Text(6)),
	}
	if record.State != SnoozeWaking && record.State != SnoozeBack {
		record.State = Snoozed
	}
	return record
}

// AddSnooze keeps a snoozed message, replacing an earlier record of the same
// message (snoozed again, or snoozed after coming back).
func (s *Store) AddSnooze(owner string, record *SnoozeRecord) error {
	return s.tx(func(c *sqlite.Conn) error {
		if _, err := c.Exec("DELETE FROM snoozed WHERE owner = ?1 AND folder = ?2 AND uid = ?3", owner, record.Folder, record.UID); err != nil {
			return err
		}
		_, err := c.Exec(`INSERT INTO snoozed (owner, id, message_id, folder, uid, origin, wake_at, retry_at, state)
			VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, 0, ?8)
			ON CONFLICT (owner, id) DO UPDATE SET message_id = excluded.message_id, folder = excluded.folder,
			  uid = excluded.uid, origin = excluded.origin, wake_at = excluded.wake_at, retry_at = 0, state = excluded.state`,
			owner, record.ID, record.MessageID, record.Folder, record.UID, record.Origin, record.WakeAt, string(record.State))
		return err
	})
}

// SnoozesIn are the records of messages now in folder (snoozed there, or
// back there).
func (s *Store) SnoozesIn(owner, folder string) ([]SnoozeRecord, error) {
	return s.all(readSnooze, "SELECT "+snoozeColumns+" FROM snoozed WHERE owner = ?1 AND folder = ?2", owner, folder)
}

// Snoozes is every record of an owner, the first to wake first.
func (s *Store) Snoozes(owner string) ([]SnoozeRecord, error) {
	return s.all(readSnooze, "SELECT "+snoozeColumns+" FROM snoozed WHERE owner = ?1 ORDER BY wake_at", owner)
}

// ClaimDueSnoozes are the snoozed messages due at now, claimed for the
// caller (one client only wakes each).
func (s *Store) ClaimDueSnoozes(owner string, now int64) (due []SnoozeRecord, err error) {
	err = s.tx(func(c *sqlite.Conn) error {
		due, err = c.All(readSnooze, "SELECT "+snoozeColumns+` FROM snoozed
			WHERE owner = ?1 AND state = 'snoozed' AND max(wake_at, retry_at) <= ?2 ORDER BY wake_at`, owner, now)
		if err != nil {
			return err
		}
		for _, r := range due {
			if _, err := c.Exec("UPDATE snoozed SET state = 'waking', claimed_at = ?3 WHERE owner = ?1 AND id = ?2", owner, r.ID, now); err != nil {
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

// NextSnooze is when the next snoozed message is due; false when none waits.
func (s *Store) NextSnooze(owner string) (int64, bool, error) {
	return s.next("SELECT min(max(wake_at, retry_at)) FROM snoozed WHERE owner = ?1 AND state = 'snoozed'", owner)
}

// SnoozeBack records that the message is back in folder under uid.
func (s *Store) SnoozeBack(owner, id, folder string, uid uint32) error {
	_, err := s.exec("UPDATE snoozed SET state = 'back', folder = ?3, uid = ?4, claimed_at = NULL WHERE owner = ?1 AND id = ?2",
		owner, id, folder, uid)
	return err
}

// SnoozeRetry records that waking failed (the server could not be reached):
// try again at at.
func (s *Store) SnoozeRetry(owner, id string, at int64) error {
	_, err := s.exec("UPDATE snoozed SET state = 'snoozed', retry_at = ?3, claimed_at = NULL WHERE owner = ?1 AND id = ?2", owner, id, at)
	return err
}

// ForgetSnoozesAt forgets the records of messages in folder (they moved on).
func (s *Store) ForgetSnoozesAt(owner, folder string, uids []uint32) error {
	return s.tx(func(c *sqlite.Conn) error {
		for _, uid := range uids {
			if _, err := c.Exec("DELETE FROM snoozed WHERE owner = ?1 AND folder = ?2 AND uid = ?3", owner, folder, uid); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteSnooze forgets a record.
func (s *Store) DeleteSnooze(owner, id string) error {
	_, err := s.exec("DELETE FROM snoozed WHERE owner = ?1 AND id = ?2", owner, id)
	return err
}

// TidySnoozes is housekeeping: messages back for longer than backMs lose
// their mark, and wakes claimed by a client that stopped are tried again.
func (s *Store) TidySnoozes(owner string, now, backMs int64) error {
	return s.tx(func(c *sqlite.Conn) error {
		if _, err := c.Exec("DELETE FROM snoozed WHERE owner = ?1 AND state = 'back' AND wake_at < ?2", owner, now-backMs); err != nil {
			return err
		}
		_, err := c.Exec("UPDATE snoozed SET state = 'snoozed', claimed_at = NULL WHERE owner = ?1 AND state = 'waking' AND claimed_at < ?2",
			owner, now-StaleClaimMs)
		return err
	})
}
