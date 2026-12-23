package vault

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// keychain is the classic keychain of the user, usually the one called "login". The newer data
// protection keychain is only open to programs in a signed bundle with a provisioning profile.
type keychain struct {
	service string // the "where" of its entries
}

// System returns the vault of this system.
func System() Source { return keychain{service: application} }

// Kind implements Source.
func (keychain) Kind() string { return "keychain" }

// Get implements Source.
func (k keychain) Get(ctx context.Context, name string) ([]byte, error) {
	text, err := inTurn(ctx, func() ([]byte, error) { return k.read(name) })
	if err != nil {
		return nil, err
	}
	key, err := decode(text)
	if err != nil {
		return nil, fmt.Errorf("the entry %q of the keychain cannot be used: %w", name, err)
	}
	return key, nil
}

// Put implements Source.
func (k keychain) Put(ctx context.Context, name string, key []byte) error {
	text, err := encode(key)
	if err != nil {
		return err
	}
	_, err = inTurn(ctx, func() ([]byte, error) { return nil, k.add(name, text) })
	return err
}

// Delete implements Source.
func (k keychain) Delete(ctx context.Context, name string) error {
	_, err := inTurn(ctx, func() ([]byte, error) { return nil, k.remove(name) })
	return err
}

// turn is held during a call into the keychain.
var turn = make(chan struct{}, 1)

// inTurn runs call and waits for it as long as ctx allows. A call cannot be ended while the
// system asks the user for a password. The next one then waits for its turn, so that there is
// never more than one question on the screen.
func inTurn(ctx context.Context, call func() ([]byte, error)) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	select {
	case turn <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	type result struct {
		text []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-turn }()
		text, err := call()
		done <- result{text, err}
	}()
	select {
	case r := <-done:
		return r.text, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (k keychain) read(name string) ([]byte, error) {
	f, err := security()
	if err != nil {
		return nil, err
	}
	query, err := f.entry(k.service, name)
	if err != nil {
		return nil, err
	}
	defer f.release(query)
	f.set(query, f.returnData, f.yes)
	var data ref
	if err := statusError(f.copyMatching(query, &data), name); err != nil {
		return nil, err
	}
	if data == 0 {
		return nil, errors.New("the keychain has returned an entry without a value")
	}
	defer f.release(data)
	n := f.dataLength(data)
	if n == 0 {
		return nil, nil
	}
	return bytes.Clone(unsafe.Slice((*byte)(f.dataBytes(data)), n)), nil
}

func (k keychain) add(name string, value []byte) error {
	f, err := security()
	if err != nil {
		return err
	}
	entry, err := f.entry(k.service, name)
	if err != nil {
		return err
	}
	defer f.release(entry)
	if err := f.setText(entry, f.attrLabel, label); err != nil {
		return err
	}
	data := f.createData(0, unsafe.Pointer(unsafe.SliceData(value)), len(value))
	if err := f.setOwned(entry, f.valueData, data); err != nil {
		return err
	}
	return statusError(f.addItem(entry, nil), name)
}

func (k keychain) remove(name string) error {
	f, err := security()
	if err != nil {
		return err
	}
	query, err := f.entry(k.service, name)
	if err != nil {
		return err
	}
	defer f.release(query)
	return statusError(f.deleteItem(query), name)
}

// The status codes of SecBase.h that mean something to the user of a Source.
const (
	statusUserCanceled          = -128
	statusNotAvailable          = -25291
	statusAuthFailed            = -25293
	statusNoSuchKeychain        = -25294
	statusDuplicateItem         = -25299
	statusItemNotFound          = -25300
	statusNoDefaultKeychain     = -25307
	statusInteractionNotAllowed = -25308
	statusInteractionRequired   = -25315
)

func statusError(status int32, name string) error {
	switch status {
	case 0:
		return nil
	case statusItemNotFound:
		return ErrNotFound
	case statusDuplicateItem:
		return errExists(name)
	case statusUserCanceled, statusAuthFailed, statusInteractionNotAllowed, statusInteractionRequired:
		// Interaction is not allowed where nobody can be asked, as in a login over SSH.
		return ErrLocked
	case statusNotAvailable, statusNoSuchKeychain, statusNoDefaultKeychain:
		return ErrUnavailable
	default:
		return fmt.Errorf(`the keychain has failed with the status %d. The command "security error %d" explains it`, status, status)
	}
}

// ref is a reference to a Core Foundation object. Whoever creates or copies one releases it.
type ref uintptr

const utf8Encoding = 0x08000100 // kCFStringEncodingUTF8

// frameworks has the functions and constants of the system that we use.
type frameworks struct {
	createDictionary func(allocator ref, capacity int, keyCallBacks, valueCallBacks uintptr) ref
	set              func(dictionary, key, value ref) // the dictionary retains both
	createString     func(allocator ref, text unsafe.Pointer, length int, encoding uint32, external bool) ref
	createData       func(allocator ref, content unsafe.Pointer, length int) ref
	dataLength       func(data ref) int
	dataBytes        func(data ref) unsafe.Pointer
	release          func(object ref)

	copyMatching func(query ref, result *ref) int32
	addItem      func(attributes ref, result *ref) int32
	deleteItem   func(query ref) int32

	keyCallBacks, valueCallBacks uintptr

	yes                                 ref // the constant "true"
	class, genericPassword              ref
	attrService, attrAccount, attrLabel ref
	valueData, returnData               ref
}

// security loads the frameworks when they are needed for the first time.
var security = sync.OnceValues(func() (*frameworks, error) {
	f, err := load()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return f, nil
})

func load() (*frameworks, error) {
	core, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		return nil, err
	}
	sec, err := purego.Dlopen("/System/Library/Frameworks/Security.framework/Security", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		return nil, err
	}

	f := new(frameworks)
	for _, s := range []struct {
		library  uintptr
		name     string
		function any      // a pointer to a function, or
		address  *uintptr // for the address of a variable, or
		value    *ref     // for its value
	}{
		{library: core, name: "CFDictionaryCreateMutable", function: &f.createDictionary},
		{library: core, name: "CFDictionarySetValue", function: &f.set},
		{library: core, name: "CFStringCreateWithBytes", function: &f.createString},
		{library: core, name: "CFDataCreate", function: &f.createData},
		{library: core, name: "CFDataGetLength", function: &f.dataLength},
		{library: core, name: "CFDataGetBytePtr", function: &f.dataBytes},
		{library: core, name: "CFRelease", function: &f.release},
		{library: core, name: "kCFTypeDictionaryKeyCallBacks", address: &f.keyCallBacks},
		{library: core, name: "kCFTypeDictionaryValueCallBacks", address: &f.valueCallBacks},
		{library: core, name: "kCFBooleanTrue", value: &f.yes},
		{library: sec, name: "SecItemCopyMatching", function: &f.copyMatching},
		{library: sec, name: "SecItemAdd", function: &f.addItem},
		{library: sec, name: "SecItemDelete", function: &f.deleteItem},
		{library: sec, name: "kSecClass", value: &f.class},
		{library: sec, name: "kSecClassGenericPassword", value: &f.genericPassword},
		{library: sec, name: "kSecAttrService", value: &f.attrService},
		{library: sec, name: "kSecAttrAccount", value: &f.attrAccount},
		{library: sec, name: "kSecAttrLabel", value: &f.attrLabel},
		{library: sec, name: "kSecValueData", value: &f.valueData},
		{library: sec, name: "kSecReturnData", value: &f.returnData},
	} {
		address, err := purego.Dlsym(s.library, s.name)
		switch {
		case err != nil:
			return nil, err
		case s.function != nil:
			purego.RegisterFunc(s.function, address)
		case s.address != nil:
			*s.address = address
		default:
			// The same as *(*ref)(unsafe.Pointer(address)), but go vet cannot know that the
			// address is not one of Go's own memory.
			*s.value = **(**ref)(unsafe.Pointer(&address))
		}
	}
	return f, nil
}

// entry returns a dictionary that names one generic password. The caller releases it.
func (f *frameworks) entry(service, account string) (ref, error) {
	entry := f.createDictionary(0, 0, f.keyCallBacks, f.valueCallBacks)
	if entry == 0 {
		return 0, errNoMemory
	}
	f.set(entry, f.class, f.genericPassword)
	if err := errors.Join(f.setText(entry, f.attrService, service), f.setText(entry, f.attrAccount, account)); err != nil {
		f.release(entry)
		return 0, err
	}
	return entry, nil
}

func (f *frameworks) setText(dictionary, key ref, text string) error {
	s := f.createString(0, unsafe.Pointer(unsafe.StringData(text)), len(text), utf8Encoding, false)
	return f.setOwned(dictionary, key, s)
}

// setOwned puts a value that was just created into a dictionary, which then is its only owner.
func (f *frameworks) setOwned(dictionary, key, value ref) error {
	if value == 0 {
		return errNoMemory
	}
	f.set(dictionary, key, value)
	f.release(value)
	return nil
}

// errNoMemory also stands for a name that is not valid UTF-8, which the engine never makes.
var errNoMemory = errors.New("the system could not create an entry for the keychain")
