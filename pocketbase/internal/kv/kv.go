// Package kv keeps short-lived keys in SQLite, in the _kv collection, for
// what Outline keeps in Redis because it must outlive one request but not
// forever: logout tokens (LogoutTokenStore) and email verification codes
// (VerificationCodes).
//
// Each key may expire. Reads ignore expired keys, and an hourly job started
// by Register deletes them.
package kv

import (
	"database/sql"
	"errors"
	"strconv"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// Collection is the name of the key-value table.
const Collection = "_kv"

// Store reads and writes keys. Writes use app's write connection, so a Store
// built on a transaction's app writes in that transaction.
type Store struct {
	app core.App
}

// New returns a Store on app.
func New(app core.App) *Store {
	return &Store{app: app}
}

// Register deletes expired keys every hour.
func Register(app core.App) {
	s := New(app)
	app.Cron().MustAdd("outlineDeleteExpiredKeys", "50 * * * *", func() {
		if _, err := s.DeleteExpired(); err != nil {
			app.Logger().Error("Failed to delete expired keys", "error", err)
		}
	})
}

// Get returns the value of key, and false when it is missing or expired.
func (s *Store) Get(key string) (string, bool, error) {
	var row struct {
		Value string `db:"value"`
	}
	err := s.app.DB().NewQuery(
		"SELECT [[value]] FROM {{" + Collection + "}} WHERE [[key]] = {:key} AND " + live,
	).Bind(dbx.Params{"key": key, "now": types.NowDateTime()}).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return row.Value, err == nil, err
}

// Set stores value at key, replacing any value it had. A ttl of 0 never
// expires.
func (s *Store) Set(key, value string, ttl time.Duration) error {
	_, err := s.app.NonconcurrentDB().NewQuery(
		"INSERT INTO {{" + Collection + "}} ([[id]], [[key]], [[value]], [[expiresAt]]) VALUES ({:id}, {:key}, {:value}, {:expiresAt}) " +
			"ON CONFLICT ([[key]]) DO UPDATE SET [[value]] = excluded.[[value]], [[expiresAt]] = excluded.[[expiresAt]]",
	).Bind(dbx.Params{"id": core.GenerateDefaultRandomId(), "key": key, "value": value, "expiresAt": expiresAt(ttl)}).Execute()
	return err
}

// GetDel deletes key and returns the value it had, like Redis GETDEL: of two
// concurrent calls only one gets the value.
func (s *Store) GetDel(key string) (string, bool, error) {
	var row struct {
		Value     string `db:"value"`
		ExpiresAt string `db:"expiresAt"`
	}
	err := s.app.NonconcurrentDB().NewQuery(
		"DELETE FROM {{" + Collection + "}} WHERE [[key]] = {:key} RETURNING [[value]], [[expiresAt]]",
	).Bind(dbx.Params{"key": key}).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if row.ExpiresAt != "" && row.ExpiresAt <= types.NowDateTime().String() {
		return "", false, nil
	}
	return row.Value, true, nil
}

// Incr adds one to the number at key and returns the result, starting from
// 0 when key is missing or expired. ttl applies when the count starts, as
// Redis INCR followed by PEXPIRE on the first increment.
func (s *Store) Incr(key string, ttl time.Duration) (int, error) {
	var row struct {
		Value string `db:"value"`
	}
	err := s.app.NonconcurrentDB().NewQuery(
		"INSERT INTO {{" + Collection + "}} ([[id]], [[key]], [[value]], [[expiresAt]]) VALUES ({:id}, {:key}, '1', {:expiresAt}) " +
			"ON CONFLICT ([[key]]) DO UPDATE SET " +
			"[[value]] = CASE WHEN " + live + " THEN CAST(CAST([[value]] AS INTEGER) + 1 AS TEXT) ELSE '1' END, " +
			"[[expiresAt]] = CASE WHEN " + live + " THEN [[expiresAt]] ELSE excluded.[[expiresAt]] END " +
			"RETURNING [[value]]",
	).Bind(dbx.Params{"id": core.GenerateDefaultRandomId(), "key": key, "expiresAt": expiresAt(ttl), "now": types.NowDateTime()}).One(&row)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(row.Value)
}

// Delete deletes keys.
func (s *Store) Delete(keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	values := make([]any, len(keys))
	for i, k := range keys {
		values[i] = k
	}
	_, err := s.app.NonconcurrentDB().Delete(Collection, dbx.In("key", values...)).Execute()
	return err
}

// DeleteExpired deletes the expired keys and returns how many it deleted.
func (s *Store) DeleteExpired() (int64, error) {
	res, err := s.app.NonconcurrentDB().NewQuery(
		// Not "NOT live", which SQLite cannot answer from the expiresAt index.
		"DELETE FROM {{" + Collection + "}} WHERE [[expiresAt]] > '' AND [[expiresAt]] <= {:now}",
	).Bind(dbx.Params{"now": types.NowDateTime()}).Execute()
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// live is the condition of a key that has not expired, given {:now}.
const live = "([[expiresAt]] = '' OR [[expiresAt]] > {:now})"

// expiresAt is when a key set now with ttl expires: never (empty) for 0.
func expiresAt(ttl time.Duration) types.DateTime {
	if ttl <= 0 {
		return types.DateTime{}
	}
	return types.NowDateTime().Add(ttl)
}
