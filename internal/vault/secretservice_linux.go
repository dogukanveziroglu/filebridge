package vault

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/dogukanveziroglu/filebridge/internal/usersession"
)

// The Secret Service is the D-Bus interface of GNOME Keyring, KWallet, KeePassXC and others:
// https://specifications.freedesktop.org/secret-service/latest/

const (
	serviceName = "org.freedesktop.secrets"
	servicePath = "/org/freedesktop/secrets"
	busName     = "org.freedesktop.DBus" // the bus itself, and its interface

	serviceInterface    = "org.freedesktop.Secret.Service"
	collectionInterface = "org.freedesktop.Secret.Collection"
	itemInterface       = "org.freedesktop.Secret.Item"
	promptInterface     = "org.freedesktop.Secret.Prompt"

	isLockedError = "org.freedesktop.Secret.Error.IsLocked"
	noReplyError  = "org.freedesktop.DBus.Error.NoReply" // the service ended during the call

	// nothing is the path that stands for "no object".
	nothing = dbus.ObjectPath("/")
)

// answerLimit is the time a service has to open a session, and then for each call; waiting for
// the user is no call. The bus may have to start the service first, perhaps while the user is
// just logging in. Tests change it.
var answerLimit = 10 * time.Second

// secretService connects for every use, because a use is rare, and because the service can be
// restarted in between or, like KeePassXC, be started later than we are.
type secretService struct{}

// System returns the vault of this system. Whether there is one shows when it is used.
func System(string) Source { return secretService{} }

// Kind implements Source.
func (secretService) Kind() string { return "secret-service" }

// Get implements Source.
func (secretService) Get(ctx context.Context, name string) ([]byte, error) {
	c, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	defer c.end()
	items, err := c.find(ctx, name)
	if err != nil {
		return nil, err
	}
	var s secret
	if err := c.call(ctx, items[0], itemInterface+".GetSecret", []any{c.session.path}, &s); err != nil {
		return nil, err
	}
	text, err := c.session.open(s)
	if err != nil {
		return nil, err
	}
	key, err := decode(text)
	if err != nil {
		return nil, fmt.Errorf("the entry %q of the Secret Service cannot be used: %w", name, err)
	}
	return key, nil
}

// IsOpen implements Looker. It looks only at the keyring in which Put keeps a key. It does not start the service, because the sign-in may be about to do
// that with the password of the user, and it does not search, because KeePassXC asks the user to unlock everything before it does.
func (secretService) IsOpen(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, answerLimit)
	defer cancel()
	conn, err := dialBus(ctx)
	if err != nil {
		return false
	}
	defer conn.Close()
	if conn.Auth(nil) != nil || conn.Hello() != nil {
		return false
	}
	isRunning, isLocked := false, true
	if conn.BusObject().CallWithContext(ctx, busName+".NameHasOwner", 0, serviceName).Store(&isRunning) != nil || !isRunning {
		return false
	}
	c := &client{conn: conn}
	collection, err := c.defaultCollection(ctx)
	if err != nil || collection == nothing {
		return false
	}
	err = c.call(ctx, collection, "org.freedesktop.DBus.Properties.Get", []any{collectionInterface, "Locked"}, &isLocked)
	return err == nil && !isLocked
}

// Put implements Source.
func (secretService) Put(ctx context.Context, name string, key []byte) error {
	text, err := encode(key)
	if err != nil {
		return err
	}
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	defer c.end()
	// The service would not mind a second item with the same attributes.
	if _, err := c.find(ctx, name); err == nil {
		return errExists(name)
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	collection, err := c.defaultCollection(ctx)
	if err != nil {
		return err
	}
	if collection == nothing {
		if collection, err = c.createCollection(ctx); err != nil {
			return err
		}
	}
	properties := map[string]dbus.Variant{
		itemInterface + ".Label":      dbus.MakeVariant(label),
		itemInterface + ".Attributes": dbus.MakeVariant(attributes(name)),
	}
	const replace = false
	var item, prompt dbus.ObjectPath
	err = c.call(ctx, collection, collectionInterface+".CreateItem", []any{properties, c.session.seal(text), replace}, &item, &prompt)
	if err != nil {
		return err
	}
	return c.ask(ctx, prompt, true)
}

// Delete implements Source.
func (secretService) Delete(ctx context.Context, name string) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	defer c.end()
	items, err := c.find(ctx, name)
	if err != nil {
		return err
	}
	for _, item := range items {
		var prompt dbus.ObjectPath
		if err := c.call(ctx, item, itemInterface+".Delete", nil, &prompt); err != nil {
			return err
		}
		if err := c.ask(ctx, prompt, true); err != nil {
			return err
		}
	}
	return nil
}

// attributes identify a key among everything else in the vault.
func attributes(name string) map[string]string {
	return map[string]string{"application": application, "key": name}
}

// client is a connection to the Secret Service.
type client struct {
	conn    *dbus.Conn
	end     context.CancelFunc // closes conn, and the service forgets the session
	session session
}

// connect returns ErrUnavailable if no service opens a session within answerLimit.
func connect(ctx context.Context) (*client, error) {
	// The connection outlives ctx, or a prompt could not be taken back when ctx ends.
	life, end := context.WithCancel(context.WithoutCancel(ctx))
	start, cancel := context.WithTimeout(ctx, answerLimit)
	defer cancel()
	stop := context.AfterFunc(start, end)

	c := &client{end: end}
	err := c.start(start, life)
	if err == nil && !stop() {
		err = start.Err()
	}
	if err == nil {
		return c, nil
	}
	end()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
}

// dialBus connects to the bus on which the vault of the user is. It never starts one of its own: that would be a stray process, and the vault is
// not there. The bus is looked for at each use, so an engine that cron has started finds it as soon as the user has signed in.
func dialBus(ctx context.Context) (*dbus.Conn, error) {
	address, err := usersession.Bus()
	if err != nil {
		return nil, err
	}
	return dbus.Dial(address, dbus.WithContext(ctx))
}

func (c *client) start(ctx, life context.Context) (err error) {
	c.conn, err = dialBus(life)
	if err != nil {
		return err
	}
	if err := c.conn.Auth(nil); err != nil {
		return err
	}
	if err := c.conn.Hello(); err != nil {
		return err
	}
	// If the service is not running, this starts it.
	return c.openSession(ctx)
}

// call calls a method of the service and stores what it returns.
func (c *client) call(ctx context.Context, object dbus.ObjectPath, method string, args []any, results ...any) error {
	limited, cancel := context.WithTimeout(ctx, answerLimit)
	defer cancel()
	err := c.conn.Object(serviceName, object).CallWithContext(limited, method, 0, args...).Store(results...)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if limited.Err() != nil {
		return fmt.Errorf("%w: the Secret Service does not answer %s", ErrUnavailable, method)
	}
	if e, ok := errors.AsType[dbus.Error](err); ok && e.Name == isLockedError {
		return ErrLocked
	}
	return fmt.Errorf("the Secret Service has refused %s: %w", method, err)
}

// find returns the items with the key, at least one. If the vault is locked, it asks the user
// to unlock it.
func (c *client) find(ctx context.Context, name string) ([]dbus.ObjectPath, error) {
	for asked := false; ; asked = true {
		var open, locked []dbus.ObjectPath
		if err := c.call(ctx, servicePath, serviceInterface+".SearchItems", []any{attributes(name)}, &open, &locked); err != nil {
			return nil, err
		}
		if len(open) > 0 {
			return open, nil
		}
		if len(locked) == 0 {
			// Some services cannot look into a locked collection, so this says nothing yet.
			collection, err := c.defaultCollection(ctx)
			if err != nil {
				return nil, err
			}
			isLocked := false
			if collection != nothing {
				err := c.call(ctx, collection, "org.freedesktop.DBus.Properties.Get", []any{collectionInterface, "Locked"}, &isLocked)
				if err != nil {
					return nil, err
				}
			}
			if !isLocked {
				return nil, ErrNotFound
			}
			locked = []dbus.ObjectPath{collection}
		}
		if asked {
			return nil, ErrLocked
		}
		var unlocked []dbus.ObjectPath
		var prompt dbus.ObjectPath
		if err := c.call(ctx, servicePath, serviceInterface+".Unlock", []any{locked}, &unlocked, &prompt); err != nil {
			return nil, err
		}
		// GNOME Keyring ends with a failed assertion when this question is taken back (seen with
		// 50.0). That would close every keyring for every program of the user, so the question
		// stays. If the user answers it later, the keyring is open for the next use.
		const takeBack = false
		if err := c.ask(ctx, prompt, takeBack); err != nil {
			return nil, err
		}
	}
}

// defaultCollection returns nothing if the user has none.
func (c *client) defaultCollection(ctx context.Context) (collection dbus.ObjectPath, err error) {
	err = c.call(ctx, servicePath, serviceInterface+".ReadAlias", []any{"default"}, &collection)
	return collection, err
}

// createCollection makes the default collection, for which the user chooses a password.
func (c *client) createCollection(ctx context.Context) (dbus.ObjectPath, error) {
	properties := map[string]dbus.Variant{
		collectionInterface + ".Label": dbus.MakeVariant("Default keyring"),
	}
	var collection, prompt dbus.ObjectPath
	if err := c.call(ctx, servicePath, serviceInterface+".CreateCollection", []any{properties, "default"}, &collection, &prompt); err != nil {
		return nothing, err
	}
	if err := c.ask(ctx, prompt, true); err != nil {
		return nothing, err
	}
	collection, err := c.defaultCollection(ctx)
	if err == nil && collection == nothing {
		err = errors.New("the Secret Service has no default collection and has not created one")
	}
	return collection, err
}

// ask shows a prompt of the service, if there is one, and waits for the user. It returns
// ErrLocked if the user refuses, and ErrUnavailable if the service ends before there is an
// answer. If takeBack is set, the prompt leaves the screen when ctx ends.
func (c *client) ask(ctx context.Context, prompt dbus.ObjectPath, takeBack bool) error {
	if prompt == nothing {
		return nil
	}
	signals := make(chan *dbus.Signal, 8)
	c.conn.Signal(signals)
	defer c.conn.RemoveSignal(signals)
	for _, wanted := range [][]dbus.MatchOption{
		{dbus.WithMatchObjectPath(prompt), dbus.WithMatchInterface(promptInterface)},
		{dbus.WithMatchSender(busName), dbus.WithMatchInterface(busName), dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(0, serviceName)},
	} {
		if err := c.conn.AddMatchSignalContext(ctx, wanted...); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("cannot wait for the prompt of the Secret Service: %w", err)
		}
	}
	// After that, no answer can come any more: a new service does not know the prompt.
	errEnded := fmt.Errorf("%w: the Secret Service has ended while it asked the user", ErrUnavailable)
	const parentWindow = ""
	if err := c.call(ctx, prompt, promptInterface+".Prompt", []any{parentWindow}); err != nil {
		if e, ok := errors.AsType[dbus.Error](err); ok && e.Name == noReplyError {
			return errEnded
		}
		return err
	}
	for {
		select {
		case <-ctx.Done():
			if takeBack {
				c.conn.Object(serviceName, prompt).Call(promptInterface+".Dismiss", dbus.FlagNoReplyExpected)
			}
			return ctx.Err()
		case s, ok := <-signals:
			if !ok {
				return errors.New("the connection to the Secret Service has ended")
			}
			if s.Name == busName+".NameOwnerChanged" {
				return errEnded
			}
			if s.Path != prompt || s.Name != promptInterface+".Completed" {
				continue
			}
			var dismissed bool
			var result dbus.Variant
			if err := dbus.Store(s.Body, &dismissed, &result); err != nil {
				return fmt.Errorf("cannot read the answer of the Secret Service: %w", err)
			}
			if dismissed {
				return ErrLocked
			}
			return nil
		}
	}
}
