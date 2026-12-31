package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// Program is the file of the program that runs, as it was when this engine has started. An update or a removal changes it while the engine
// goes on, and otherwise nobody would hear of that: the engine has the old program in its memory, and answers the new one as before.
type Program struct {
	path        string
	was         fs.FileInfo // nil if nobody could read it
	stop, start string
}

// LookAtProgram is for before everything that an engine waits for, such as its home folder: an update can come in that time too. stop and start
// are the commands that end this engine and start the next one, for the texts to the user.
func LookAtProgram(path, stop, start string) Program {
	was, err := os.Stat(path)
	if err != nil {
		was = nil
	}
	return Program{path, was, stop, start}
}

// warnings says whether this engine is not the program any more that is installed.
func (p Program) warnings() []string {
	if p.was == nil {
		return nil
	}
	now, err := os.Stat(p.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return []string{fmt.Sprintf("The program filebridge is not at its place any more: %s. This engine goes on without it until you sign out or switch the computer off. "+
			"If you have removed filebridge, your connections and what was not sent yet are still on this computer.", p.path)}
	case err != nil || os.SameFile(p.was, now) && p.was.Size() == now.Size() && p.was.ModTime().Equal(now.ModTime()):
		return nil
	}
	return []string{fmt.Sprintf("filebridge was updated or installed again, and this engine is still the one from before, version %s. Everything goes on with it. To use the new one, close what programs have open "+
		"in folders of filebridge, and run “%s” and then “%s”. Transfers go on where they were. Folders that you have not mounted with --at-start have to be mounted again.", Version, p.stop, p.start)}
}
