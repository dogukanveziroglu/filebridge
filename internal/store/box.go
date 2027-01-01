package store

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	formatName = "filebridge-store"
	// In withJumps, a connection can lead through another one. An engine that does not know that would connect directly, so it must not
	// open such a file. In withDetails, a connection can have Details, which such an engine would lose. In withLenses, one can be built on
	// others, and an older engine would write to the right server at a wrong place. In withCertificates, one can have Certificates, which an
	// older engine would lose. In withVaults, one can have a Vault, which only reads: an older engine does not know its type, and would lose what
	// is kept of it. A file has the lowest version that says everything, so one without any of that stays open to an older engine.
	withoutJumps     = 1
	withJumps        = 2
	withDetails      = 3
	withLenses       = 4
	withCertificates = 5
	withVaults       = 6
	// A pending creation keeps the encrypted root id across restarts. Once it is complete, an older engine can use the vault again.
	withPendingVault = 7
	newest           = withPendingVault
)

// header is line 1 of the file. Everybody can read it, and nobody can change it without the
// key, because it is authenticated together with the payload.
type header struct {
	Format  string `json:"format"`
	Version int    `json:"version"`
	Nonce   []byte `json:"nonce"`
	Slots   []slot `json:"slots"`
}

// slot holds the data key of the store, wrapped by a key that is kept somewhere else.
type slot struct {
	Source string `json:"source"` // the kind of the vault.Source that has the key
	Name   string `json:"name"`   // of the key there; for a key file its full path
	ID     string `json:"id"`     // tells a wrong key from a damaged slot
	Nonce  []byte `json:"nonce"`
	Key    []byte `json:"key"`
}

// payload is the secret part of the file. A new field needs a new version, because an
// older engine would drop it with its next save.
type payload struct {
	Connections []Connection `json:"connections"`
	TrustedKeys []TrustedKey `json:"trusted_keys"`
}

// box seals content with the data key of a store.
type box struct {
	dataKey []byte
	slots   []slot
}

var (
	errWrongKey = errors.New("this is the key of another store")
	errDamaged  = errors.New("the content does not match its checksum")
	errNewer    = errors.New("a newer version of filebridge has written it")
)

func random(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

// newBox returns a box with a new data key, which the given key opens.
func newBox(source, name string, key []byte) (box, error) {
	wrapper, err := chacha20poly1305.NewX(key)
	if err != nil {
		return box{}, err
	}
	s := slot{Source: source, Name: name, ID: keyID(key), Nonce: random(chacha20poly1305.NonceSizeX)}
	dataKey := random(chacha20poly1305.KeySize)
	s.Key = wrapper.Seal(nil, s.Nonce, dataKey, nil)
	return box{dataKey: dataKey, slots: []slot{s}}, nil
}

func keyID(key []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("filebridge key id"))
	return hex.EncodeToString(mac.Sum(nil)[:8])
}

// open returns the data key, errWrongKey or errDamaged.
func (s slot) open(key []byte) ([]byte, error) {
	if wrapper, err := chacha20poly1305.NewX(key); err == nil {
		if dataKey, err := wrapper.Open(nil, s.Nonce, s.Key, nil); err == nil {
			return dataKey, nil
		}
	}
	if s.ID == keyID(key) {
		return nil, errDamaged
	}
	return nil, errWrongKey
}

// seal returns a whole file.
func (b box) seal(content *Memory) ([]byte, error) {
	// Unlike the older encoder, this one refuses text that is not valid UTF-8 instead of
	// changing it.
	plain, err := jsonv2.Marshal(content.payload())
	if err != nil {
		return nil, err
	}
	h := header{Format: formatName, Version: content.version(), Nonce: random(chacha20poly1305.NonceSizeX), Slots: b.slots}
	line, err := jsonv2.Marshal(h)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.NewX(b.dataKey)
	if err != nil {
		return nil, err
	}
	return append(append(bytes.Clone(line), '\n'), aead.Seal(nil, h.Nonce, plain, line)...), nil
}

// sealedFile is a file whose header has been read.
type sealedFile struct {
	header
	line   []byte
	sealed []byte
}

// parse reads what can be read without a key. Its error is errNewer or about damage.
func parse(file []byte) (sealedFile, error) {
	line, sealed, found := bytes.Cut(file, []byte{'\n'})
	if !found {
		return sealedFile{}, errors.New("its first line is incomplete")
	}
	// The version comes first: a newer header can have fields that we do not know.
	var v struct {
		Format  string `json:"format"`
		Version int    `json:"version"`
	}
	if err := json.Unmarshal(line, &v); err != nil || v.Format != formatName || v.Version < 1 {
		return sealedFile{}, errors.New("it does not begin like a store of filebridge")
	}
	if v.Version > newest {
		return sealedFile{}, errNewer
	}
	f := sealedFile{line: line, sealed: sealed}
	if err := jsonv2.Unmarshal(line, &f.header, jsonv2.RejectUnknownMembers(true)); err != nil {
		return sealedFile{}, errors.New("its first line cannot be read")
	}
	valid := len(f.Slots) > 0 && len(f.Nonce) == chacha20poly1305.NonceSizeX && len(sealed) >= chacha20poly1305.Overhead
	for _, s := range f.Slots {
		valid = valid && len(s.Nonce) == chacha20poly1305.NonceSizeX
	}
	if !valid {
		return sealedFile{}, errors.New("a part of it is missing")
	}
	return f, nil
}

// open decrypts the content.
func (f sealedFile) open(dataKey []byte) (*Memory, error) {
	aead, err := chacha20poly1305.NewX(dataKey)
	if err != nil {
		return nil, errDamaged
	}
	plain, err := aead.Open(nil, f.Nonce, f.sealed, f.line)
	if err != nil {
		return nil, errDamaged
	}
	var p payload
	// A field that we do not know would be lost with the next save.
	if err := jsonv2.Unmarshal(plain, &p, jsonv2.RejectUnknownMembers(true)); err != nil {
		// Not with the text of the error, which can repeat a secret.
		return nil, errors.New("its content is not what this version of filebridge writes")
	}
	for i, c := range p.Connections {
		if note := c.Options[NoteOption]; note != "" && c.Note == "" { // from an engine without notes
			p.Connections[i].Note = note
			delete(c.Options, NoteOption)
		}
	}
	return newContent(p), nil
}
