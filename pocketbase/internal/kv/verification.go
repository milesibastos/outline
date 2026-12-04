package kv

import (
	"crypto/subtle"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
)

// Email verification codes, as server/utils/VerificationCode.ts: a code
// lasts 10 minutes and allows 10 guesses.
const (
	verificationTTL         = 10 * time.Minute
	verificationMaxAttempts = 10
)

// VerificationCodeStore keeps the one-time codes of email sign-in, per
// workspace and email address.
type VerificationCodeStore struct {
	kv *Store
}

// VerificationCodes returns the verification code store on app.
func VerificationCodes(app core.App) *VerificationCodeStore {
	return &VerificationCodeStore{kv: New(app)}
}

// Generate returns a random six-digit code.
func (v *VerificationCodeStore) Generate() string {
	return security.RandomStringWithAlphabet(6, "0123456789")
}

// Store saves code for the email address in the workspace, replacing any
// earlier one, for 10 minutes. The guess count starts over, so guesses at an
// earlier code cannot lock out the new one; codes can be requested 10 times
// an hour from an address, so that allows 100 guesses an hour of a million.
func (v *VerificationCodeStore) Store(teamID, email, code string) error {
	if err := v.kv.Set(verificationKey(teamID, email), code, verificationTTL); err != nil {
		return err
	}
	return v.kv.Delete(attemptsKey(teamID, email))
}

// Verify reports whether code is the stored code. Each call counts as a
// guess, and after 10 guesses the code is deleted, so it cannot be guessed
// by brute force.
func (v *VerificationCodeStore) Verify(teamID, email, code string) (bool, error) {
	stored, ok, err := v.kv.Get(verificationKey(teamID, email))
	if err != nil || !ok {
		return false, err
	}
	attempts, err := v.kv.Incr(attemptsKey(teamID, email), verificationTTL)
	if err != nil {
		return false, err
	}
	if attempts > verificationMaxAttempts {
		return false, v.Delete(teamID, email)
	}
	return subtle.ConstantTimeCompare([]byte(stored), []byte(code)) == 1, nil
}

// Spend deletes the code and its guess count once it has been used, and
// reports whether the code was still stored, like Redis GETDEL: of two
// concurrent calls only one spends it.
func (v *VerificationCodeStore) Spend(teamID, email string) (bool, error) {
	_, ok, err := v.kv.GetDel(verificationKey(teamID, email))
	if err != nil || !ok {
		return false, err
	}
	return true, v.kv.Delete(attemptsKey(teamID, email))
}

// Delete deletes the code and its guess count, once it has been used.
func (v *VerificationCodeStore) Delete(teamID, email string) error {
	return v.kv.Delete(verificationKey(teamID, email), attemptsKey(teamID, email))
}

func verificationKey(teamID, email string) string {
	return "email_verification_code:" + teamID + ":" + normalizeEmail(email)
}

func attemptsKey(teamID, email string) string {
	return "email_verification_attempts:" + teamID + ":" + normalizeEmail(email)
}

func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}
