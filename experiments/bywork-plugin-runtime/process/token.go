package process

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"bywork.internal/pluginruntime/contract"
)

// Tokens issues one-time confirmation tokens. Only the trusted UI shell calls
// Issue, with the person's browser session; the agent has a service identity
// that Issue refuses. A token is bound to the person, the subject (a task or
// a human task), the action and the hash of the values shown on screen.
type Tokens struct {
	mu   sync.Mutex
	key  []byte
	used map[string]bool
	ttl  time.Duration
	now  func() time.Time
}

func NewTokens(now func() time.Time) *Tokens {
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	return &Tokens{key: k, used: map[string]bool{}, ttl: 10 * time.Minute, now: now}
}

var (
	ErrNotHuman      = errors.New("process: confirmation tokens are only issued to a person's UI session")
	ErrBadToken      = errors.New("process: confirmation token is invalid")
	ErrTokenUsed     = errors.New("process: confirmation token was already used")
	ErrTokenExpired  = errors.New("process: confirmation token expired")
	ErrTokenMismatch = errors.New("process: confirmation token does not match this person, action or values")
)

// Issue returns a token. caller.Kind must be "human".
func (t *Tokens) Issue(caller contract.Actor, subject, action, valuesHash string) (string, error) {
	if caller.Kind != "human" {
		return "", ErrNotHuman
	}
	nonce := make([]byte, 8)
	_, _ = rand.Read(nonce)
	exp := t.now().Add(t.ttl).Unix()
	body := fmt.Sprintf("%s|%s|%s|%s|%d|%s", caller.ID, subject, action, valuesHash, exp, hex.EncodeToString(nonce))
	return base64.RawURLEncoding.EncodeToString([]byte(body)) + "." + t.sign(body), nil
}

// Verify checks and consumes a token.
func (t *Tokens) Verify(token string, caller contract.Actor, subject, action, valuesHash string) error {
	b64, sig, ok := strings.Cut(token, ".")
	if !ok {
		return ErrBadToken
	}
	raw, err := base64.RawURLEncoding.DecodeString(b64)
	if err != nil || !hmac.Equal([]byte(sig), []byte(t.sign(string(raw)))) {
		return ErrBadToken
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 6 {
		return ErrBadToken
	}
	var exp int64
	fmt.Sscan(parts[4], &exp)
	if t.now().Unix() > exp {
		return ErrTokenExpired
	}
	if parts[0] != caller.ID || parts[1] != subject || parts[2] != action || parts[3] != valuesHash {
		return ErrTokenMismatch
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.used[sig] {
		return ErrTokenUsed
	}
	t.used[sig] = true
	return nil
}

func (t *Tokens) sign(body string) string {
	m := hmac.New(sha256.New, t.key)
	m.Write([]byte(body))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}
