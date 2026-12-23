package vault

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"math/big"

	"github.com/godbus/dbus/v5"
)

// encrypted is the name of the only cipher that the Secret Service specification knows. It
// keeps a key out of the memory of the bus and out of its debug output. It does not prove who
// the other side is; for that, we trust the user's bus.
const encrypted = "dh-ietf1024-sha256-aes128-cbc-pkcs7"

const primeSize = 128 // bytes

var (
	// prime is the Second Oakley Group of RFC 2409, section 6.2.
	prime, _ = new(big.Int).SetString(""+
		"FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD129024E088A67CC74"+
		"020BBEA63B139B22514A08798E3404DDEF9519B3CD3A431B302B0A6DF25F1437"+
		"4FE1356D6D51C245E485B576625E7EC6F44C42E9A637ED6B0BFF5CB6F406B7ED"+
		"EE386BFB5A899FA5AE9F24117C4B1FE649286651ECE65381FFFFFFFFFFFFFFFF", 16)
	generator = big.NewInt(2)
)

// session is what both sides have agreed on.
type session struct {
	path dbus.ObjectPath
	key  []byte // nil if the service has no encryption
}

// secret is the type (oayays) of the specification.
type secret struct {
	Session     dbus.ObjectPath
	Parameters  []byte // the initialisation vector, if the session is encrypted
	Value       []byte
	ContentType string
}

// openSession opens an encrypted session if the service offers one, and else a plain one.
func (c *client) openSession(ctx context.Context) error {
	open := func(algorithm string, input any, output *dbus.Variant) error {
		return c.call(ctx, servicePath, serviceInterface+".OpenSession", []any{algorithm, dbus.MakeVariant(input)}, output, &c.session.path)
	}
	private := new(big.Int).SetBytes(random(primeSize))
	var output dbus.Variant
	err := open(encrypted, publicKey(private), &output)
	if e, ok := errors.AsType[dbus.Error](err); ok && e.Name == "org.freedesktop.DBus.Error.NotSupported" {
		return open("plain", "", &output)
	}
	if err != nil {
		return err
	}
	peer, ok := output.Value().([]byte)
	if !ok {
		return errors.New("the Secret Service has sent no public key")
	}
	c.session.key, err = sharedKey(private, peer)
	return err
}

func publicKey(private *big.Int) []byte {
	return new(big.Int).Exp(generator, private, prime).FillBytes(make([]byte, primeSize))
}

func sharedKey(private *big.Int, peer []byte) ([]byte, error) {
	public := new(big.Int).SetBytes(peer)
	// With 0, 1 or prime-1, everybody would know the result.
	if one := big.NewInt(1); public.Cmp(one) <= 0 || public.Cmp(new(big.Int).Sub(prime, one)) >= 0 {
		return nil, errors.New("the Secret Service has sent an invalid public key")
	}
	common := new(big.Int).Exp(public, private, prime).FillBytes(make([]byte, primeSize))
	return hkdf.Key(sha256.New, common, nil, "", aes.BlockSize)
}

// seal prepares a text for the service.
func (s session) seal(text []byte) secret {
	sealed := secret{Session: s.path, Parameters: []byte{}, Value: text, ContentType: "text/plain"}
	if s.key == nil {
		return sealed
	}
	padding := aes.BlockSize - len(text)%aes.BlockSize
	sealed.Value = append(bytes.Clone(text), bytes.Repeat([]byte{byte(padding)}, padding)...)
	sealed.Parameters = random(aes.BlockSize)
	cipher.NewCBCEncrypter(s.block(), sealed.Parameters).CryptBlocks(sealed.Value, sealed.Value)
	return sealed
}

// open returns the text of a secret that the service has sent.
func (s session) open(sealed secret) ([]byte, error) {
	if s.key == nil {
		return sealed.Value, nil
	}
	errDecrypt := errors.New("the answer of the Secret Service cannot be decrypted")
	n := len(sealed.Value)
	if len(sealed.Parameters) != aes.BlockSize || n == 0 || n%aes.BlockSize != 0 {
		return nil, errDecrypt
	}
	text := make([]byte, n)
	cipher.NewCBCDecrypter(s.block(), sealed.Parameters).CryptBlocks(text, sealed.Value)
	padding := int(text[n-1])
	if padding == 0 || padding > aes.BlockSize || !bytes.Equal(text[n-padding:], bytes.Repeat([]byte{byte(padding)}, padding)) {
		return nil, errDecrypt
	}
	return text[:n-padding], nil
}

func (s session) block() cipher.Block {
	block, err := aes.NewCipher(s.key)
	if err != nil {
		panic(err) // only the length can be wrong, and sharedKey sets it
	}
	return block
}

func random(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}
