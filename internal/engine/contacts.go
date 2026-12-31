package engine

import (
	"errors"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// tellAgain is how often the clients hear of a server that goes on answering. A copy hears from it many times in a second.
const tellAgain = time.Minute

// contacts knows how it was when each server was used for the last time, see wire.Contact. Nothing depends on that: it is what people see beside
// a connection, so that nobody has to check one that is at work.
type contacts struct {
	mu   sync.Mutex
	all  map[string]*wire.Contact // by the ids of the connections
	told map[string]time.Time     // when the clients have heard of an answer
	// forgotten is when a connection has become another one. What has begun before that is about the server that it led to then.
	forgotten map[string]time.Time
	tell      func(wire.Contact)
}

func newContacts() *contacts {
	return &contacts{all: map[string]*wire.Contact{}, told: map[string]time.Time{}, forgotten: map[string]time.Time{}, tell: func(wire.Contact) {}}
}

// Subscribe implements api.Contacts. There is one subscriber.
func (c *contacts) Subscribe(tell func(wire.Contact)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tell = tell
}

// of returns what is known of a connection.
func (c *contacts) of(id string) wire.Contact {
	c.mu.Lock()
	defer c.mu.Unlock()
	if known := c.all[id]; known != nil {
		return *known
	}
	return wire.Contact{Connection: id}
}

// heard is rcl.Runtime.Heard.
func (c *contacts) heard(id string, begun time.Time, err error) {
	isAnswer := err == nil
	switch wire.CodeOf(err) {
	case wire.CodePathNotFound, wire.CodeNotAFolder, wire.CodeRemoteDenied: // the server has said that
		isAnswer = true
	case wire.CodeRemoteUnreachable, wire.CodeRemoteTimeout, wire.CodeRemoteAuthFailed, wire.CodeTrustRequired, wire.CodeCodeRequired:
	default:
		if !isAnswer { // it can be about anything, also about this computer
			return
		}
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !begun.After(c.forgotten[id]) {
		return
	}
	known := c.all[id]
	if known == nil {
		known = &wire.Contact{Connection: id}
		c.all[id] = known
	}
	if isAnswer {
		isNews := known.Failure != nil || known.AnsweredAt == nil || now.Sub(c.told[id]).Abs() >= tellAgain
		known.AnsweredAt, known.FailedAt, known.Failure = &now, nil, nil
		if isNews {
			c.told[id] = now
			c.tell(*known)
		}
		return
	}
	e, _ := errors.AsType[*wire.Error](err) // which has the code
	isNews := known.Failure == nil || known.Failure.Code != e.Code || known.Failure.Message != e.Message
	known.FailedAt, known.Failure = &now, &wire.ErrorPayload{Code: e.Code, Message: e.Message, Retryable: e.Code.Retryable(), Details: e.Details}
	if isNews {
		c.tell(*known)
	}
}

// forget is for a connection that leads somewhere else now, has another password, or is gone.
func (c *contacts) forget(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forgotten[id] = time.Now()
	if c.all[id] != nil {
		delete(c.all, id)
		delete(c.told, id)
		c.tell(wire.Contact{Connection: id})
	}
}
