package testssh

import (
	"fmt"
	"slices"
	"sync"

	"golang.org/x/crypto/ssh"
)

// Ask asks one round of questions over keyboard-interactive, and returns what the client has answered. Without questions, it only shows the
// text.
type Ask func(name, text string, questions ...Question) (answers []string, err error)

// Question is one field of a round.
type Question struct {
	Text string
	Echo bool
}

// Codes is the interview of a server with a password and a one-time code, as PAM does it with the module of Google: each code works once, and
// the account is locked after three wrong sign-ins one after the other.
type Codes struct {
	// NoPassword leaves the question for it out, as after a key.
	NoPassword bool

	mu    sync.Mutex
	made  int
	valid []string
	seen  []string // all answers to the question for a code
	wrong int      // of them
	row   int      // of wrong sign-ins
}

// New returns the next code.
func (c *Codes) New() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.made++
	code := fmt.Sprintf("%06d", 480000+37*c.made)
	c.valid = append(c.valid, code)
	return code
}

// Interview is for Config.Interview.
func (c *Codes) Interview(ask Ask) error {
	password := Password
	if !c.NoPassword {
		answers, err := ask("", "", Question{Text: "Password: "})
		if err != nil {
			return err
		}
		password = answers[0]
	}
	answers, err := ask("", "", Question{Text: "Verification code: "})
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, answers[0])
	at := slices.Index(c.valid, answers[0])
	if at < 0 {
		c.wrong++
	}
	if at < 0 || password != Password || c.row >= 3 {
		c.row++
		return errRefused
	}
	c.valid, c.row = slices.Delete(c.valid, at, at+1), 0
	return nil
}

// Seen returns every answer to the question for a code, and how many of them were wrong.
func (c *Codes) Seen() (answers []string, wrong int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.seen), c.wrong
}

// interviews lets the server talk with a client as Config.Interview says.
func (s *Server) interviews(meta ssh.ConnMetadata, challenge ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
	s.mu.Lock()
	interview := s.cfg.Interview
	s.mu.Unlock()
	if interview == nil {
		return nil, errRefused
	}
	err := interview(func(name, text string, questions ...Question) ([]string, error) {
		texts, echos := make([]string, len(questions)), make([]bool, len(questions))
		for i, q := range questions {
			texts[i], echos[i] = q.Text, q.Echo
		}
		answers, err := challenge(name, text, texts, echos)
		if err == nil && len(answers) != len(questions) {
			err = errRefused
		}
		return answers, err
	})
	if err == nil && meta.User() != User {
		err = errRefused
	}
	return nil, err
}

// setInterview puts Config.Interview into the ways to sign in, behind the one of Config.After.
func (s *Server) setInterview(config *ssh.ServerConfig) {
	next := &ssh.PartialSuccessError{Next: ssh.ServerAuthCallbacks{KeyboardInteractiveCallback: s.interviews}}
	key, password := config.PublicKeyCallback, config.PasswordCallback
	switch s.cfg.After {
	case "publickey":
		config.PasswordCallback = nil
		config.PublicKeyCallback = func(meta ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if _, err := key(meta, k); err != nil {
				return nil, err
			}
			return nil, next
		}
	case "password":
		config.PublicKeyCallback = nil
		config.PasswordCallback = func(meta ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			if _, err := password(meta, p); err != nil {
				return nil, err
			}
			return nil, next
		}
	default:
		config.KeyboardInteractiveCallback = s.interviews
		if s.cfg.AuthorizedKey == nil {
			config.PublicKeyCallback = nil
		}
		if !s.cfg.OffersPassword {
			config.PasswordCallback = nil
			break
		}
		config.PasswordCallback = func(meta ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			_, _ = password(meta, p)
			return nil, errRefused // PAM has taken it for the code too
		}
	}
}

// SetInterview changes Config.Interview, as if somebody had turned a second step on or off. Open connections stay.
func (s *Server) SetInterview(interview func(ask Ask) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Interview = interview
}

// SignIns returns how many clients have got in so far.
func (s *Server) SignIns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.signIns
}

// Sessions returns how many sessions are open, the most that were open at the same time in one connection, and how many there were in all. A
// session is a channel for files or for a command.
func (s *Server) Sessions() (open, most, all int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		open += c.sessions
	}
	return open, s.most, s.begun
}

// mayBegin counts one more session, if Config.MaxSessions allows it.
func (s *Server) mayBegin(c *conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.MaxSessions > 0 && c.sessions >= s.cfg.MaxSessions {
		return false
	}
	c.sessions++
	s.begun++
	s.most = max(s.most, c.sessions)
	return true
}

func (s *Server) ends(c *conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c.sessions--
}
