package imap

import "sync"

// maxVerdicts is the most verdicts kept; beyond that they start over.
const maxVerdicts = 200_000

// verdicts remember whether messages have files attached, by folder,
// UIDVALIDITY and UID (a message under one UID never changes), so
// has:attachment reads each message's BODYSTRUCTURE once. An account's
// connections share them.
type verdicts struct {
	mu      sync.Mutex
	folders map[string]*folderVerdicts
	count   int
}

type folderVerdicts struct {
	uidValidity uint32
	files       map[uint32]bool
}

func (v *verdicts) get(folder string, uidValidity, uid uint32) (files, known bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.folders[folder]
	if f == nil || f.uidValidity != uidValidity {
		return false, false
	}
	files, known = f.files[uid]
	return files, known
}

func (v *verdicts) put(folder string, uidValidity uint32, files map[uint32]bool) {
	if uidValidity == 0 {
		// Without it, a UID can come to mean another message.
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for uid, has := range files {
		if v.count >= maxVerdicts {
			v.folders, v.count = nil, 0
		}
		f := v.folders[folder]
		if f == nil || f.uidValidity != uidValidity {
			if f != nil {
				v.count -= len(f.files)
			}
			f = &folderVerdicts{uidValidity, map[uint32]bool{}}
			if v.folders == nil {
				v.folders = map[string]*folderVerdicts{}
			}
			v.folders[folder] = f
		}
		if _, known := f.files[uid]; !known {
			v.count++
		}
		f.files[uid] = has
	}
}
