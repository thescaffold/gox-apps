package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
)

// The sealed form of a message's secret values lives beside its redacted data
// only until the message is delivered: the process that sends it may not be
// the one that stored it (a worker sends what the web process queued), so the
// values cross through the database, encrypted.
//
// The key comes from NOTIFICATION_SEAL_KEY, else HMAC_KEY, which every process
// of an install shares. With neither, a key is made for this process alone and
// a warning logged: a message stored here can be sent only from here.

const sealPrefix = "v1."

var (
	processKeyOnce sync.Once
	processKey     []byte
)

// ErrNotSealed is Open's error for a value that is not a sealed one.
var ErrNotSealed = errors.New("notification: not a sealed value")

func sealKey() []byte {
	for _, k := range []string{"NOTIFICATION_SEAL_KEY", "HMAC_KEY"} {
		if v := os.Getenv(k); strings.TrimSpace(v) != "" {
			mac := hmac.New(sha256.New, []byte(v))
			mac.Write([]byte("scaffold notification: sealed message data v1"))
			return mac.Sum(nil)
		}
	}
	processKeyOnce.Do(func() {
		processKey = make([]byte, 32)
		if _, err := rand.Read(processKey); err != nil {
			panic(err)
		}
		slog.Default().Warn("notification: neither NOTIFICATION_SEAL_KEY nor HMAC_KEY is set; a message's codes and links can be sent only by the process that stored it")
	})
	return processKey
}

func gcm() (cipher.AEAD, error) {
	block, err := aes.NewCipher(sealKey())
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Seal encrypts plain, bound to context (a message's reference), so the sealed
// value opens only for the same message.
func Seal(plain []byte, context string) (string, error) {
	a, err := gcm()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, a.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := a.Seal(nonce, nonce, plain, []byte(context))
	return sealPrefix + base64.RawURLEncoding.EncodeToString(out), nil
}

// Open decrypts what Seal made for the same context.
func Open(sealed, context string) ([]byte, error) {
	rest, ok := strings.CutPrefix(sealed, sealPrefix)
	if !ok {
		return nil, ErrNotSealed
	}
	raw, err := base64.RawURLEncoding.DecodeString(rest)
	if err != nil {
		return nil, ErrNotSealed
	}
	a, err := gcm()
	if err != nil {
		return nil, err
	}
	if len(raw) < a.NonceSize() {
		return nil, ErrNotSealed
	}
	plain, err := a.Open(nil, raw[:a.NonceSize()], raw[a.NonceSize():], []byte(context))
	if err != nil {
		return nil, errors.New("notification: the sealed values do not open with this process's key (NOTIFICATION_SEAL_KEY or HMAC_KEY must be the same on every process)")
	}
	return plain, nil
}
