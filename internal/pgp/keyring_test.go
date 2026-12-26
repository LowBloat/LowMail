package pgp

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestTheKeyringLocksAfterTheIdleTime(t *testing.T) {
	key := alice().unlocked
	synctest.Test(t, func(t *testing.T) {
		const id = "FINGERPRINT"
		ring := new(Keyring)
		if _, ok := ring.Get(id); ok || ring.IsUnlocked(id) {
			t.Error("an empty ring has a key")
		}
		ring.Insert(id, key, 15*time.Minute)
		time.Sleep(14 * time.Minute)
		if got, ok := ring.Get(id); !ok || got != key {
			t.Fatal("locked too early")
		}
		time.Sleep(14 * time.Minute)
		if !ring.IsUnlocked(id) {
			t.Error("use is to restart the idle time")
		}
		time.Sleep(time.Minute)
		if ring.IsUnlocked(id) {
			t.Error("looking is not to restart it")
		}
		if _, ok := ring.Get(id); ok {
			t.Error("still unlocked")
		}
		synctest.Wait()
		if len(ring.held) != 0 {
			t.Error("the key is still in memory")
		}

		// Nobody asks for the key any more: it goes all the same.
		ring.Insert(id, key, time.Minute)
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(ring.held) != 0 {
			t.Error("the key is still in memory")
		}

		// A key inserted again has a time of its own.
		ring.Insert(id, key, time.Minute)
		time.Sleep(30 * time.Second)
		ring.Insert(id, key, time.Hour)
		time.Sleep(time.Minute)
		if !ring.IsUnlocked(id) {
			t.Error("the first timer locked the key")
		}

		// No auto-lock: until the account closes.
		ring.Insert(id, key, 0)
		ring.Insert("OTHER", key, 0)
		time.Sleep(1000 * time.Hour)
		if !ring.IsUnlocked(id) {
			t.Error("locked by itself")
		}
		ring.Lock(id)
		if ring.IsUnlocked(id) || !ring.IsUnlocked("OTHER") {
			t.Error("Lock is for one key")
		}
		ring.Insert(id, key, time.Minute)
		ring.LockAll()
		if ring.IsUnlocked(id) || ring.IsUnlocked("OTHER") {
			t.Error("LockAll is for all")
		}
	})
}

func TestTheIdleTimeGoesOnWhileTheComputerSleeps(t *testing.T) {
	now := time.Now()
	h := heldKey{idle: 15 * time.Minute, used: now.Add(-time.Minute)}
	if h.expired(now) {
		t.Error("expired too early")
	}
	// Only the wall clock went on.
	h.used = now.Round(0).Add(-8 * time.Hour)
	if !h.expired(now) {
		t.Error("the key survived the night")
	}
}
