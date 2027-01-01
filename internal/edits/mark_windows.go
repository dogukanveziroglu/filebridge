package edits

import "os"

// marksAsForeign gives a copy the mark that browsers give to what they have loaded, so that Office opens it protected. A disk without such marks takes none.
func marksAsForeign(file string) {
	_ = os.WriteFile(file+":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0o600)
}
