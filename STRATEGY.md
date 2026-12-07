# milesibastos/outline Strategy

## Vision

`milesibastos/outline` exists so that a team can run Outline with one Go binary on PocketBase, one SQLite file and a small Node sidecar, instead of a Node server with Postgres and Redis.
It serves people who self-host Outline and want the same web app, the same API and the same data with much less to operate.
It owns exactly one thing: the Go server in `pocketbase/`, which answers Outline's API the way the Node server does.

### The Node server is the specification

The upstream Node code stays in the repository and is never deleted; the cutover only takes it out of the deploy (#153).
Every port starts from the Node implementation and its tests, and the Node tests are rewritten in Go (#39, #140, #141, #143, #149).
Parity covers the details a client can see: payload shapes, error ids, validation order, pagination and timestamps (#152, #159, #168, #169).
Where Go and Node differ, Node is right, unless the difference is written down as a deliberate divergence (#71 answers 409 where Node would wait on a row lock).
A bug that Node also has may be fixed in Go alone, because people run the Go server and every edit to Node code is one more conflict in the next upstream merge; the fix is written down as a divergence.
The Node code changes only where the fork runs it too, in the sidecar or a helper the sidecar loads (#167).

### The web app stays upstream's

The React client keeps talking to the server only through `ApiClient`, and the Go server answers the same routes.
A client change is accepted when it removes a server dependency, behind a switch that keeps the Node server working (`REALTIME_TRANSPORT` picks socket.io or PocketBase realtime, #42).
It is also accepted when it brings a PocketBase capability to the people who run Outline, such as scheduled backups to S3, so they need not open the PocketBase dashboard.

### One process, one file

The deploy has no Postgres, no Redis and no external queue (#14, #136, #153).
What Redis did becomes a SQLite table or in-memory state, and row locks become a single writer inside a transaction (#4, #14).
Scale is vertical: one server process owns the database, next to one sidecar.
PocketBase's own mechanisms are used where they fit: auth records, file storage, realtime, mail settings, backups and migrations (#3, #6, #40, #42).
PocketBase's API rules stay locked to superusers; Outline's policies are enforced in Go handlers (#1, #10).

### Node only where Go has no answer

The sidecar runs Y.js collaboration and ProseMirror conversions, keeps no data and stores everything through the Go server (#15, #162).
It reuses upstream Node code in place, isolating database access, rather than copying it (#126).
Replacing the sidecar with Go is optional future work, not a goal.

### Upstream stays reachable

Every Node file has a rule in `pocketbase/internal/porting/map.txt`, and a test fails when one has none (#35).
Upstream changes are merged and reapplied in Go, starting from the commit in `porting/synced.txt` (#82, #158).
Fork-only Node changes are kept few and named in the map as `fork`.

### Proved in the running app

A change is done when build, vet and tests pass and the binary has been run with the real sidecar or web app (#8, #118).
Acceptance drives upstream's web app in a browser against the Go server, and a cutover from a real Node deploy.

### Scope

It adds features upstream Outline lacks only where PocketBase already provides them; making them reachable is the concrete gain of running on PocketBase.
It is not a cluster, a hosted service or a PocketBase admin app; the PocketBase dashboard is for superusers only.
It does not port upstream's update telemetry.
It does not edit upstream's architecture documents; fork documents live beside them in `docs/fork/`.

A change aligns when it makes the Go server answer like the Node server, removes an operational dependency, brings a PocketBase capability to Outline's admins, or keeps upstream changes easy to reapply.
A change should be resisted when it deletes or rewrites upstream Node code without need, changes behavior upstream already has without recording a divergence, needs a second database or process to share state, or opens PocketBase's own API around Outline's policies.
