//go:build !windows && !darwin && !linux

package secrets

func newStore(string, string) *Store {
	return &Store{failed: "The system password store is not available.", backend: folder("")}
}
