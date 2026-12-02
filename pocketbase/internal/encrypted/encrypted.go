// Package encrypted ports the Encrypted column decorator
// (server/models/decorators/Encrypted.ts): values JSON encoded, encrypted
// with AES-256-CBC under SECRET_KEY, and stored as the initialization vector
// followed by the ciphertext. PocketBase keeps the bytes base64 encoded in a
// text field, as import-postgres copies Outline's bytea columns, so values
// encrypted by the Node server decrypt here and the other way around.
package encrypted

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// ErrKey is returned when SECRET_KEY is not the 32 byte hex key the Node
// server requires.
var ErrKey = errors.New("SECRET_KEY must be 64 hexadecimal characters to encrypt secrets")

// ErrCiphertext is returned for a stored value that is not one Encrypt made
// with the key.
var ErrCiphertext = errors.New("encrypted: invalid ciphertext")

// Encrypt encrypts value with secretKey (SECRET_KEY, hex) and returns the
// base64 of iv || ciphertext. Like the decorator's setter, the plaintext is
// JSON.stringify(value), quotes included.
func Encrypt(secretKey, value string) (string, error) {
	b, err := block(secretKey)
	if err != nil {
		return "", err
	}
	text, err := stringify(value)
	if err != nil {
		return "", err
	}
	out := make([]byte, aes.BlockSize, aes.BlockSize+len(text)+aes.BlockSize)
	if _, err := rand.Read(out); err != nil {
		return "", err
	}

	// PKCS#7 padding, as Node's cipher.final() adds.
	pad := aes.BlockSize - len(text)%aes.BlockSize
	plain := append(text, bytes.Repeat([]byte{byte(pad)}, pad)...)
	ct := make([]byte, len(plain))
	cipher.NewCBCEncrypter(b, out[:aes.BlockSize]).CryptBlocks(ct, plain)
	return base64.StdEncoding.EncodeToString(append(out, ct...)), nil
}

// Decrypt reverses Encrypt. An empty value decrypts to an empty string, as
// a NULL column reads as null, and so do an empty plaintext and a JSON null
// or empty object, as the decorator's getter returns its default for them.
func Decrypt(secretKey, stored string) (string, error) {
	if stored == "" {
		return "", nil
	}
	b, err := block(secretKey)
	if err != nil {
		return "", err
	}
	raw, err := base64.StdEncoding.DecodeString(stored)
	if err != nil || len(raw) < 2*aes.BlockSize || len(raw)%aes.BlockSize != 0 {
		return "", ErrCiphertext
	}
	iv, ct := raw[:aes.BlockSize], raw[aes.BlockSize:]
	plain := make([]byte, len(ct))
	cipher.NewCBCDecrypter(b, iv).CryptBlocks(plain, ct)
	pad := int(plain[len(plain)-1])
	if pad == 0 || pad > aes.BlockSize || !bytes.Equal(plain[len(plain)-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) {
		return "", ErrCiphertext
	}
	return parse(plain[:len(plain)-pad])
}

func block(secretKey string) (cipher.Block, error) {
	key, err := hex.DecodeString(secretKey)
	if err != nil || len(key) != 32 {
		return nil, ErrKey
	}
	return aes.NewCipher(key)
}

// stringify is JSON.stringify of a string: no HTML escaping, no newline.
func stringify(value string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// parse is the decorator getter's JSON.parse of the plaintext.
func parse(text []byte) (string, error) {
	if len(text) == 0 {
		return "", nil
	}
	var value any
	if err := json.Unmarshal(text, &value); err != nil {
		return "", ErrCiphertext
	}
	switch v := value.(type) {
	case string:
		return v, nil
	case nil:
		return "", nil
	case map[string]any:
		if len(v) == 0 {
			return "", nil
		}
	case []any:
		if len(v) == 0 {
			return "", nil
		}
	}
	return "", ErrCiphertext
}
