/*
Package files ports Outline's file storage (server/storage/files and the
attachments and files API routes) to PocketBase.

Files live in PocketBase's filesystem under their Outline storage key
(uploads/<userId>/<attachmentId>/<name>), so PocketBase's storage settings
decide between the local disk (pb_data/storage) and S3; there is no separate
Local and S3 implementation. Attachment metadata stays in the attachments
collection.

The endpoints keep the Node server's request and response shapes, so the web
client's upload flow works unchanged: attachments.create returns a signed
form for files.create (mode "post"), and downloads go through
attachments.redirect to a signed files.get URL. Also ported:
attachments.list, attachments.delete (which removes the file too),
attachments.createFromUrl (which downloads remote and data: URLs through
internal/fetch, so private addresses are refused unless listed in
ALLOWED_PRIVATE_IP_ADDRESSES), Range requests, the per-preset size limits,
content types and ACLs, CSRF checks and rate limits, and the hourly cleanup
of expired import uploads. Errors use
Outline's {ok, error, status, message} envelope from internal/api.

# Configuration

ConfigFromEnv reads the Node server's variables:

  - SECRET_KEY signs upload and download URLs, with the same key and format
    as the Node server, so URLs signed by one verify on the other.
  - URL is the public origin for signed URLs.
  - FILE_STORAGE_PREFIX is the folder for Outline's files inside PocketBase
    storage (default "outline"). Set it to empty when PocketBase's S3
    settings point at a bucket Outline already filled.
  - FILE_STORAGE_UPLOAD_MAX_SIZE, FILE_STORAGE_IMPORT_MAX_SIZE and
    FILE_STORAGE_WORKSPACE_IMPORT_MAX_SIZE are the size limits, with the
    Node server's fallbacks.
  - AWS_S3_ACL is the ACL of non-avatar attachments (default private).

# Differences from the Node server

File names in new keys are capped at 234 bytes rather than 255, so that
PocketBase's local storage, which writes through a temporary
<name>.<hex>.tmp file, can store them. Only public-read attachments are
served without authorization; any other ACL is treated as private.

Requests are attributed to the workspace user of the Outline session from
internal/auth, read by auth.OptionalUser so signed and public downloads
still work without one (override with Config.ResolveActor).

Attaching files to a document and listing its attachments check Outline's
document policies from internal/policy (Config.CanUpdateDocument and
Config.CanReadDocument).

attachments.createFromUrl downloads in the request instead of scheduling
UploadAttachmentFromUrlTask and waiting for it, with the same result: the
attachment, or a 400 and no attachment.

# Not ported yet

  - Presigned PUT uploads, and audit events for attachment changes.
*/
package files
