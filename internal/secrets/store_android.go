package secrets

import "path/filepath"

func newStore(_, dataDir string) *Store {
	s := &Store{failed: "The password could not be saved."}
	if dataDir == "" {
		s.failed = "The password store is not ready."
		s.backend = folder("")
		return s
	}
	s.backend = folder(filepath.Join(dataDir, "secrets"))
	return s
}
