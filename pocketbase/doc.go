/*
Command outline-pocketbase is the Go rewrite of Outline's server, built on
PocketBase (https://pocketbase.io, v0.40). It is a work in progress: today it
carries Outline's schema as PocketBase collections. The API, sign-in, file
storage, search and collaboration follow.

	go run . serve    # http://127.0.0.1:8090/_/
	go test ./...

# Layout

  - main.go: the PocketBase app.
  - migrations/: Go migrations. 1764612000_outline_schema.go imports
    outline_collections.json, which holds all 41 Outline tables.
  - records/: records.New, which creates records with Outline's column
    defaults, from records/defaults.json.
  - checks/: record validators for Outline's CHECK constraints, which
    collections cannot express.
  - cmd/schemagen/: generates outline_collections.json and
    records/defaults.json from a Postgres database migrated with Outline's
    Sequelize migrations.

# Regenerating the collections

Migrate a Postgres database with "yarn sequelize db:migrate", then:

	go run ./cmd/schemagen -dsn postgres://user@localhost/outline \
	  -out migrations/outline_collections.json -defaults records/defaults.json

The files are only written once every query has succeeded. schemagen logs
the CHECK constraints it finds; add any new one to checks/.

Once the schema starts changing on the Go side, new changes go in new
migrations instead.

# How the schema is mapped

  - Table: base collection with the same name. users replaces PocketBase's
    starter auth collection.
  - View (backlinks, collection_users, collection_groups): dropped. They only
    alias other tables for old code.
  - CHECK constraint: record validator in checks/.
  - Column DEFAULT: value set by records.New.
  - id uuid: id text field holding a uuid. New ids are random v4 uuids.
  - uuid with a single-column foreign key: relation field, with
    cascadeDelete when the key is ON DELETE CASCADE and required when NOT
    NULL. A nullable key without ON DELETE (NO ACTION or RESTRICT) is plain
    uuid text instead, such as the keys of the events audit log.
  - Other uuid: text, max 36.
  - varchar(n) / text: text, max n / 100MB.
  - jsonb, json, arrays: json, max 50MB.
  - bytea (documents.state, encrypted secrets, passkey keys): text, base64
    encoded.
  - Enum: select with the enum's values.
  - createdAt / updatedAt: autodate.
  - Other timestamps, date: date.
  - Integers / floats: number (integers with onlyInt).
  - Boolean: bool.
  - tsvector: dropped, as search moves to SQLite FTS5.
  - Composite primary key (group_users): generated id plus a unique index on
    the old key.

Collection and field ids are derived from names, so regenerating is stable.

# Things that behave differently

  - collectionId is renamed outlineCollectionId, because PocketBase reserves
    collectionId on every record. It affects 12 collections.
  - Empty means an empty string, not NULL. PocketBase stores empty text,
    dates and relations as empty strings, so a "deletedAt" IS NULL check
    becomes a comparison with the empty string. Unique indexes skip rows
    where a nullable column is empty, matching Postgres, where NULLs never
    collide.
  - NOT NULL is only enforced on relations. PocketBase's required on a text,
    number or bool means non-empty, non-zero or true.
  - Column defaults only apply to records made with records.New. A record
    from core.NewRecord starts with false, 0 or an empty string.
  - Optional foreign keys without ON DELETE do not block deletes. Postgres
    refuses to delete a row that one still points to. PocketBase would clear
    a relation, so these keys are plain uuid text and keep the id of the
    deleted row instead, for example documents.createdById,
    collections.archivedById and shares.revokedById. Check for references
    before deleting.
  - All API rules are locked (superusers only). Outline's permission policies
    will be enforced in Go handlers, not through PocketBase's API.
  - GIN indexes are dropped: the trigram index on titles, the search vectors,
    teams.previousSubdomains and documents.ownerIds.
*/
package main
