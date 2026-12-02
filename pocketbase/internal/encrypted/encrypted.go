// Package encrypted ports the Encrypted column decorator
// (server/models/decorators/Encrypted.ts): values encrypted with AES-256-CBC
// under SECRET_KEY, stored as the initialization vector followed by the
// ciphertext. PocketBase keeps the bytes base64 encoded in a text field, as
// import-postgres copies Outline's bytea columns, so values encrypted by the
// Node server decrypt here and the other way around.
package encrypted

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
)

// ErrKey is returned when SECRET_KEY is not the 32 byte hex key the Node
// server requires.
var ErrKey = errors.New("SECRET_KEY must be 64 hexadecimal characters to encrypt secrets")

// ErrCiphertext is returned for a stored value that is not one Encrypt made
// with the key.
var ErrCiphertext = errors.New("encrypted: invalid ciphertext")

func block(secretKey string) (cipher.Block, error) {
	key, err := hex.DecodeString(secretKey)
	if err != nil || len(key) != 32 {
		return nil, ErrKey
	}
	return aes.NewCipher(key)
}

// Encrypt encrypts value with secretKey (SECRET_KEY, hex) and returns the
// base64 of iv || ciphertext.
func Encrypt(secretKey, value string) (string, error) {
	b, err := block(secretKey)
	if err != nil {
		return "", err
	}
	out := make([]byte, aes.BlockSize, aes.BlockSize+len(value)+aes.BlockSize)
	if _, err := rand.Read(out); err != nil {
		return "", err
	}

	// PKCS#7 padding, as Node's cipher.final() adds.
	pad := aes.BlockSize - len(value)%aes.BlockSize
	plain := append([]byte(value), bytes.Repeat([]byte{byte(pad)}, pad)...)
	ct := make([]byte, len(plain))
	cipher.NewCBCEncrypter(b, out[:aes.BlockSize]).CryptBlocks(ct, plain)
	return base64.StdEncoding.EncodeToString(append(out, ct...)), nil
}

// Decrypt reverses Encrypt. An empty value decrypts to an empty string, as
// a NULL column reads as null.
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
	return string(plain[:len(plain)-pad]), nil
}
