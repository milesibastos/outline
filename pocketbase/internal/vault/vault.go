// Package vault encrypts column values the way Outline's @Encrypted
// decorator does (server/models/decorators/Encrypted.ts), so values written
// by the Node server, and copied over by import-postgres, read the same.
//
// A value is JSON encoded, then encrypted with AES-256-CBC (PKCS#7 padding)
// under SECRET_KEY, a 64 character hex string. The stored bytes are the
// 16 byte IV followed by the ciphertext. Postgres keeps them in a bytea
// column; PocketBase keeps them base64 encoded in a text field.
package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ErrKey is returned when SECRET_KEY is not 32 bytes of hex.
var ErrKey = errors.New("vault: SECRET_KEY must be 64 hex characters")

// ErrMalformed is returned for a value that is not encrypted text at all.
var ErrMalformed = errors.New("vault: malformed value")

// ErrBadDecrypt is returned for encrypted text that does not decrypt with
// the key: SECRET_KEY changed since it was written.
var ErrBadDecrypt = errors.New("vault: bad decrypt, SECRET_KEY may have changed since the value was written")

// CheckKey returns ErrKey when secretKey cannot encrypt values.
func CheckKey(secretKey string) error {
	_, err := block(secretKey)
	return err
}

func block(secretKey string) (cipher.Block, error) {
	key, err := hex.DecodeString(secretKey)
	if err != nil || len(key) != 32 {
		return nil, ErrKey
	}
	return aes.NewCipher(key)
}

// Encrypt JSON encodes value and encrypts it, returning the base64 text to
// store.
func Encrypt(secretKey string, value any) (string, error) {
	b, err := block(secretKey)
	if err != nil {
		return "", err
	}
	plain, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	plain = append(plain, bytes.Repeat([]byte{byte(pad)}, pad)...)
	out := make([]byte, aes.BlockSize+len(plain))
	iv := out[:aes.BlockSize]
	if _, err := rand.Read(iv); err != nil {
		return "", err
	}
	cipher.NewCBCEncrypter(b, iv).CryptBlocks(out[aes.BlockSize:], plain)
	return base64.StdEncoding.EncodeToString(out), nil
}

// Decrypt decrypts stored base64 text and JSON decodes it into dest. As in
// Encrypted.ts's getter, an empty value, null, or an empty object or array
// reads as no value and leaves dest unchanged.
func Decrypt(secretKey, stored string, dest any) error {
	b, err := block(secretKey)
	if err != nil {
		return err
	}
	raw, err := base64.StdEncoding.DecodeString(stored)
	if err != nil || len(raw) < 2*aes.BlockSize || len(raw)%aes.BlockSize != 0 {
		return ErrMalformed
	}
	plain := make([]byte, len(raw)-aes.BlockSize)
	cipher.NewCBCDecrypter(b, raw[:aes.BlockSize]).CryptBlocks(plain, raw[aes.BlockSize:])
	pad := int(plain[len(plain)-1])
	if pad == 0 || pad > aes.BlockSize || !bytes.Equal(plain[len(plain)-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) {
		// Node's decipher fails here with "bad decrypt": the key changed.
		return ErrBadDecrypt
	}
	body := plain[:len(plain)-pad]
	if isEmpty(body) {
		return nil
	}
	if err := json.Unmarshal(body, dest); err != nil {
		return fmt.Errorf("vault: %w", err)
	}
	return nil
}

// isEmpty reports whether the decrypted JSON is a value Encrypted.ts reads
// as the column's default: no JSON at all ("Unexpected end of JSON input"),
// or null, {} or [] (isEmpty(value) && typeof value === "object").
func isEmpty(body []byte) bool {
	if len(bytes.TrimSpace(body)) == 0 {
		return true
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return false
	}
	switch v := v.(type) {
	case nil:
		return true
	case map[string]any:
		return len(v) == 0
	case []any:
		return len(v) == 0
	}
	return false
}

// EncryptToken encrypts a provider token for a column the Node server
// encrypts. Without a usable SECRET_KEY the token is kept as it is, so
// sign-in still works; an empty token stays empty.
func EncryptToken(secretKey, token string) string {
	if token == "" {
		return token
	}

	// A string always encodes, so the key is all that can fail.
	encrypted, err := Encrypt(secretKey, token)
	if err != nil {
		return token
	}
	return encrypted
}

// DecryptToken reads a column EncryptToken wrote. A value that is not
// encrypted text, or any value without a usable SECRET_KEY, is returned as
// it is: it was written in plain text, before tokens were encrypted or
// without SECRET_KEY. Hex digits alone are plain text too, though they are
// also valid base64: opaque tokens often look like that (GitLab's are 64 hex
// digits), while the base64 of an IV and ciphertext practically never does.
// Encrypted text that does not decrypt is ErrBadDecrypt, so it is never sent
// anywhere as a token.
func DecryptToken(secretKey, stored string) (string, error) {
	var token string
	switch err := Decrypt(secretKey, stored, &token); {
	case stored == "" || errors.Is(err, ErrKey) || errors.Is(err, ErrMalformed) || isHex(stored):
		return stored, nil
	case errors.Is(err, ErrBadDecrypt):
		return "", err
	case err != nil:
		// Under another key, about one value in 256 still ends in valid
		// padding and only fails to decode: the key changed all the same.
		return "", fmt.Errorf("%w: %w", ErrBadDecrypt, err)
	}
	return token, nil
}

// isHex reports whether s is made of hex digits only.
func isHex(s string) bool {
	return strings.Trim(s, "0123456789abcdefABCDEF") == ""
}
