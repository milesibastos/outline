# syntax=docker/dockerfile:1

# The image of the Go PocketBase server and the Node collaboration sidecar,
# built from the repository root. See "Deploying" in doc.go. The syntax line
# above fetches a frontend with COPY --exclude (Dockerfile 1.19), which the
# one built into older Docker Engines lacks.

ARG APP_PATH=/opt/outline

# Every dependency, to build the web app and the sidecar.
FROM node:26.13.1 AS deps

ARG APP_PATH
WORKDIR $APP_PATH
COPY package.json yarn.lock .yarnrc.yml ./
COPY patches ./patches
RUN npm install -g corepack && corepack enable

FROM deps AS web
ENV NODE_OPTIONS="--max-old-space-size=8192"
RUN yarn install --immutable --network-timeout 1000000
COPY --exclude=pocketbase . .
ARG CDN_URL
RUN yarn build

# Production dependencies only, in their own stage so that the layer only
# changes with the lockfile.
FROM deps AS prod-deps
RUN yarn workspaces focus --production

# The Go server. modernc.org/sqlite is pure Go, so the binary needs no cgo.
FROM golang:1.27-bookworm AS server

WORKDIR /src
COPY pocketbase/go.mod pocketbase/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY pocketbase/ ./
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/outline-pocketbase .

# ---
FROM node:26.13.1-slim AS runner

LABEL org.opencontainers.image.source="https://github.com/milesibastos/outline"

ARG APP_PATH
WORKDIR $APP_PATH
ENV NODE_ENV=production
# See Dockerfile: fewer glibc malloc arenas for the Node process.
ENV MALLOC_ARENA_MAX=2

# The same user and group (1001) as the Node server's image. Run by name from
# PATH, PocketBase keeps its data in pb_data under the working directory,
# which is this one.
RUN groupadd --gid 1001 nodejs && \
    useradd --uid 1001 --gid nodejs --no-create-home --shell /usr/sbin/nologin nodejs && \
    mkdir pb_data && \
    chown nodejs:nodejs pb_data

# The slim image has no CA bundle, which the Go server needs for outbound
# HTTPS (sign-in providers, SMTP, S3, link unfurls).
COPY --from=server /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt

COPY --from=prod-deps $APP_PATH/node_modules ./node_modules
# What the Go server reads from WEB_ROOT (the client build with its
# translations, public assets and the Welcome collection), and the sidecar.
COPY --from=web $APP_PATH/package.json ./package.json
COPY --from=web $APP_PATH/public ./public
COPY --from=web $APP_PATH/server/onboarding ./server/onboarding
COPY --from=web $APP_PATH/build ./build
COPY --from=server /out/outline-pocketbase ./outline-pocketbase

ENV WEB_ROOT=$APP_PATH \
    PATH=$APP_PATH:$PATH

VOLUME $APP_PATH/pb_data

USER nodejs

HEALTHCHECK --interval=1m --start-period=1m --start-interval=2s CMD node -e "fetch('http://127.0.0.1:3000/api/health').then(r=>process.exit(r.ok?0:1),()=>process.exit(1))"

EXPOSE 3000
CMD ["outline-pocketbase", "serve", "--http=0.0.0.0:3000"]
