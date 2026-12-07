# milesibastos/outline Strategy

## Vision

<!-- vision: author-approved 2026-12-07 -->

`milesibastos/outline` exists so that a team can run Outline with one Go binary on PocketBase, one SQLite file and a small Node sidecar, instead of a Node server with Postgres and Redis.
It serves people who self-host Outline and want the same web app, the same API and the same data with much less to operate, plus the features the fork adds on top.
It owns exactly one thing: the Go server in `pocketbase/`, which answers Outline's API the way the Node server does.

### The Node server is the specification

The upstream Node code stays in the repository and is never deleted; the cutover only takes it out of the deploy (#153).
Every port starts from the Node implementation and its tests, and the Node tests are rewritten in Go (#39, #140, #141, #143, #149).
Parity covers the details a client can see: payload shapes, error ids, validation order, pagination and timestamps (#152, #159, #168, #169).
Where Go and Node differ, Node is right, unless the difference is written down as a deliberate divergence (#71 answers 409 where Node would wait on a row lock).
CI runs the Go, sidecar and web app tests, not the Node server's tests with Postgres and Redis: the Node tests that matter are rewritten in Go, and CI time goes to what the fork deploys.
A bug that Node also has may be fixed in Go alone, because people run the Go server and every edit to Node code is one more conflict in the next upstream merge; the fix is written down as a divergence.
The Node code changes only where the fork runs it too, in the sidecar or a helper the sidecar loads (#167).

### The web app stays upstream's

The React client keeps talking to the server only through `ApiClient`, and the Go server answers the same routes.
A client change is accepted when it removes a server dependency, behind a switch that keeps the Node server working (`REALTIME_TRANSPORT` picks socket.io or PocketBase realtime, #42).
It is also accepted when it adds a feature the fork offers, such as PocketBase's scheduled backups to S3 in the workspace settings or a PDF export from the Go server.

### No Postgres, no Redis

The deploy has no Postgres, no Redis and no external queue (#14, #136, #153).
A Node deploy moves in one cutover that only reads its Postgres, so going back is starting the Node server again (#153); the fork does not run both servers over synced databases.
What Redis did becomes a SQLite table or in-memory state, and row locks become a single writer inside a transaction (#4, #14).
Scale is vertical: one server process owns the database, next to one sidecar.
High availability is welcome on top of that: continuous replication of the SQLite file to S3 (Litestream, for instance) and a read-only second Go server behind the proxy that takes over when the first one fails.
Larger teams ask for it before they leave the Node server, and replication alone already protects the data; it must not bring Postgres or Redis back.
PocketBase's own mechanisms are used where they fit: auth records, file storage, realtime, mail settings, backups and migrations (#3, #6, #40, #42).
PocketBase's API rules stay locked to superusers; Outline's policies are enforced in Go handlers (#1, #10).
Integrations use Outline's API with API keys, OAuth or MCP, not PocketBase's record API or SDK: its rules would have to reproduce memberships, groups, shares and drafts, and any gap leaks data.

### Node only where Go has no answer

The sidecar runs Y.js collaboration and ProseMirror conversions, keeps no data and stores everything through the Go server (#15, #162).
It reuses upstream Node code in place, isolating database access, rather than copying it (#126).
The fork does not replace the sidecar with Go: the sidecar reuses upstream's editor code, which changes every week, and in Go each editor change would become a hand port where one conversion difference corrupts documents.

### Upstream stays reachable

Every Node file has a rule in `pocketbase/internal/porting/map.txt`, and a test fails when one has none (#35).
Upstream changes are merged and reapplied in Go, starting from the commit in `porting/synced.txt` (#82, #158).
Fork-only Node changes are kept few and named in the map as `fork`.
An upstream feature that needs something only Postgres has, such as pgvector, is still ported, with the closest SQLite or Go approximation, even when its results differ from Node's; the difference is recorded as a divergence, so people on the fork get the feature.

### Proved in the running app

A change is done when build, vet and tests pass and the binary has been run with the real sidecar or web app (#8, #118).
Acceptance drives upstream's web app in a browser against the Go server, and a cutover from a real Node deploy.

### Scope

It may add features upstream Outline lacks, whether PocketBase provides them or the Go server does, because the fork owns its server and a small feature costs little there.
Parity binds the behavior upstream already has; a new feature has no Node code to follow and is specified by its own tests.
It is an independent fork: it takes upstream's changes but is not shaped to be merged back into outline/outline, because upstream would then set its pace and scope, and the fork's own features and high availability would count against it.
It is not a hosted service or a PocketBase admin app; the PocketBase dashboard is for superusers only.
It does not port upstream's update telemetry.
It does not edit upstream's architecture documents; fork documents live beside them in `docs/fork/`.

A change aligns when it makes the Go server answer like the Node server, removes an operational dependency, adds a feature people who run Outline ask for, or keeps upstream changes easy to reapply.
A change should be resisted when it deletes or rewrites upstream Node code without need, changes behavior upstream already has without recording a divergence, brings back Postgres, Redis or another shared service, opens PocketBase's own API around Outline's policies, replaces the sidecar's upstream editor code with Go, or bends the fork toward being merged upstream.
