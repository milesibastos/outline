/*
Package pgimport copies an existing Outline Postgres database into the
PocketBase database, so a workspace can move to the Go server with its data.
It backs the import-postgres command:

	outline-pocketbase import-postgres --dsn postgres://user:pass@host/outline \
	  [--files-dir /var/lib/outline/data] [--files-prefix outline]

The Postgres database must be migrated to the Outline version the
collections were generated from (see "Regenerating the collections" in the
module's doc.go). A Postgres with a table or column the collections lack is
refused, as is one lacking a table or column they have (an older
Outline's), unless --allow-missing-columns leaves those collections empty
and those fields at their column's default (empty without one). The
PocketBase database must not hold Outline records yet; the command applies
PocketBase's migrations first. Stop Outline before the import: it reads one
consistent snapshot, so changes made while it runs are left out.

# What is copied

  - Every table except SequelizeMeta, into the collection of the same name.
    A table or column with nowhere to go stops the import before anything is
    written, as its data would be lost. Search vectors are not copied.
  - Values are converted by the collection's fields, as described under "How
    the schema is mapped" in doc.go: collectionId goes to
    outlineCollectionId, NULL becomes the empty value, arrays and jsonb
    become JSON, binary columns (documents.state, encrypted tokens) are
    base64 encoded, and timestamps keep millisecond precision. Passkey
    public keys are base64url encoded without padding instead, as
    internal/auth reads them (binaryEncodings in import.go).
    createdAt and updatedAt keep their values.
  - group_users, which has no id in Postgres, gets generated ids.
  - Records are inserted directly, without validation or hooks, since
    Postgres already enforced the constraints. No audit events are written.
  - Accounts: users who are not deleted are grouped into accounts the way
    internal/auth links them at sign-in. Users who share an email (ignoring
    case) or a provider identity (authentication_providers.name and
    user_authentications.providerId) are one person. The account takes the
    name, avatar and email of its most recently active user, and each
    identity becomes a PocketBase _externalAuths link, so people sign in
    with the same providers as before. An account holds at most one user
    per workspace: when two users of one workspace share an email, the
    older one gets an account of its own without email, and a warning is
    printed. Accounts get an unusable random password, as password sign-in
    is off.
  - The FTS5 search indexes are rebuilt once the records are in.
  - Files, with --files-dir: everything under Outline's local storage
    folder (FILE_STORAGE_LOCAL_ROOT_DIR), at the same keys, into PocketBase's
    filesystem under --files-prefix. For S3, skip it and point PocketBase's
    S3 settings at Outline's bucket with FILE_STORAGE_PREFIX="" instead.

All records are written in one transaction, so a failed import leaves the
PocketBase database as it was. Files are copied after it commits.

# Verification

After the copy, the command checks the result against the same Postgres
snapshot and exits with an error if anything differs:

  - Row counts of every table.
  - For every column, how many rows hold a value (not NULL, empty, false or
    0), which catches a column that did not come across.
  - Binary values, by SHA-256 of the decoded bytes.
  - Relations that point at a missing record.
  - The FTS5 indexes' integrity, and that every document and collection is
    indexed.
  - That every user who can sign in has an account and every identity is
    linked.

Attachments whose file is not in PocketBase's filesystem after a
--files-dir copy are listed, but do not fail the import, as Outline may
already have been missing them.

# Testing

TestImport needs a Postgres database migrated with Outline's migrations
("yarn db:migrate", or sequelize-cli with only sequelize and pg installed,
since the migrations need nothing else). It works on a copy, so the role
needs CREATEDB:

	PGIMPORT_TEST_DSN=postgres://postgres:postgres@localhost/outline \
	  go test ./internal/pgimport/

The test fills every table with rows generated from the column types, plus
a few set up for accounts, search and files, imports them and signs in
through internal/auth on the result.
*/
package pgimport
