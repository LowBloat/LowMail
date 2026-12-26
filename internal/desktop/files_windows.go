package desktop

import "os"

// markFromInternet writes the Mark of the Web. A disk that cannot hold it
// (FAT) goes without.
func markFromInternet(path string) {
	_ = os.WriteFile(path+":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0o600)
}
