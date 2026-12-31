package testssh

import (
	"io"
	"strings"

	"github.com/pkg/sftp"
)

// FreezeFolder makes the server say nothing any more to requests about a folder, what is in it and the files that are open there, like
// one with a disk that does not answer. path is absolute. The folder above can still be listed. As with OpenSSH, the answers to one
// client come in the order of its requests: after such a request, its connection is silent, and the others work.
//
// It is for files in memory and for a server with a habit.
func (s *Server) FreezeFolder(path string) {
	s.t.Helper()
	if s.cfg.Program != "" || s.cfg.Dir != "" && s.cfg.Links == NoHabit {
		s.t.Fatal("testssh: this server cannot freeze a folder")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.frozen[path] == nil {
		s.frozen[path] = make(chan struct{})
	}
}

// UnfreezeFolder ends FreezeFolder. The server then does what it was asked for meanwhile.
func (s *Server) UnfreezeFolder(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.frozen[path] != nil {
		close(s.frozen[path])
		delete(s.frozen, path)
	}
}

// Held returns how many requests wait for UnfreezeFolder.
func (s *Server) Held() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held
}

// waitFor returns when none of the paths is in a frozen folder.
func (s *Server) waitFor(paths ...string) {
	count := func(more int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.held += more
	}
	for _, path := range paths {
		for thawed := s.frozenAbove(path); thawed != nil; thawed = s.frozenAbove(path) {
			count(1)
			<-thawed
			count(-1)
		}
	}
}

func (s *Server) frozenAbove(path string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	for folder, thawed := range s.frozen {
		if strings.HasPrefix(path+"/", folder+"/") {
			return thawed
		}
	}
	return nil
}

// partlyFrozen is in front of the files, and holds back the requests about frozen folders.
type partlyFrozen struct {
	sftp.Handlers
	waitFor func(paths ...string)
}

func (f partlyFrozen) handlers() sftp.Handlers {
	return sftp.Handlers{FileGet: f, FilePut: f, FileCmd: f, FileList: f}
}

func (f partlyFrozen) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	f.waitFor(r.Filepath)
	file, err := f.FileGet.Fileread(r)
	if err != nil {
		return nil, err
	}
	return readerAt{file, func(p []byte, offset int64) (int, error) {
		f.waitFor(r.Filepath)
		return file.ReadAt(p, offset)
	}}, nil
}

func (f partlyFrozen) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	f.waitFor(r.Filepath)
	file, err := f.FilePut.Filewrite(r)
	if err != nil {
		return nil, err
	}
	return writerAt{file, func(p []byte, offset int64) (int, error) {
		f.waitFor(r.Filepath)
		return file.WriteAt(p, offset)
	}}, nil
}

func (f partlyFrozen) Filecmd(r *sftp.Request) error {
	f.waitFor(r.Filepath, r.Target)
	return f.FileCmd.Filecmd(r)
}

func (f partlyFrozen) PosixRename(r *sftp.Request) error {
	f.waitFor(r.Filepath, r.Target)
	return f.FileCmd.(sftp.PosixRenameFileCmder).PosixRename(r)
}

func (f partlyFrozen) StatVFS(r *sftp.Request) (*sftp.StatVFS, error) {
	f.waitFor(r.Filepath)
	if files, ok := f.FileCmd.(sftp.StatVFSFileCmder); ok {
		return files.StatVFS(r)
	}
	return nil, sftp.ErrSSHFxOpUnsupported
}

func (f partlyFrozen) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	f.waitFor(r.Filepath)
	return f.FileList.Filelist(r)
}

func (f partlyFrozen) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	f.waitFor(r.Filepath)
	return f.FileList.(sftp.LstatFileLister).Lstat(r)
}
