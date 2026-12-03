# The image of the Go PocketBase server and the Node collaboration sidecar.
# Build it from the repository root:
#
#   docker build -f pocketbase/Dockerfile -t outline-pocketbase .
#
# The image runs the Go server by default. The sidecar is the same image with
# the command "node build/server/sidecar/index.js"; docker-compose.yml next to
# this file runs both. The "Deploying" section of doc.go explains the settings.

ARG APP_PATH=/opt/outline

# The web app and the sidecar, built as the Node server's image builds them
# (Dockerfile.base), then reduced to production dependencies.
FROM node:26.13.1 AS web

ARG APP_PATH
WORKDIR $APP_PATH
ENV NODE_OPTIONS="--max-old-space-size=8192"

COPY package.json yarn.lock .yarnrc.yml ./
COPY patches ./patches
RUN npm install -g corepack && \
    corepack enable && \
    yarn install --immutable --network-timeout 1000000 && \
    yarn cache clean

COPY --exclude=pocketbase . .
ARG CDN_URL
RUN yarn build && \
    yarn workspaces focus --production && \
    yarn cache clean

# The Go server. modernc.org/sqlite is pure Go, so the binary needs no cgo.
FROM golang:1.27-bookworm AS server

WORKDIR /src
COPY pocketbase/go.mod pocketbase/go.sum ./
RUN go mod download
COPY pocketbase/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/outline-pocketbase .

# ---
FROM node:26.13.1-slim AS runner

LABEL org.opencontainers.image.source="https://github.com/milesibastos/outline"

ARG APP_PATH
WORKDIR $APP_PATH
ENV NODE_ENV=production
# See Dockerfile: fewer glibc malloc arenas for the Node process.
ENV MALLOC_ARENA_MAX=2

# The same user and group (1001) as the Node server's image.
RUN groupadd --gid 1001 nodejs && \
    useradd --uid 1001 --gid nodejs --no-create-home --shell /usr/sbin/nologin nodejs && \
    mkdir -p /var/lib/outline/data && \
    chown -R nodejs:nodejs /var/lib/outline

# The slim image has no CA bundle, which the Go server needs for outbound
# HTTPS (sign-in providers, SMTP, S3, link unfurls).
COPY --from=server /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=server /out/outline-pocketbase /usr/local/bin/outline-pocketbase

# What the Go server reads from WEB_ROOT (the client build, translations,
# public assets and the Welcome collection), and the sidecar with its
# dependencies.
COPY --from=web $APP_PATH/build ./build
COPY --from=web $APP_PATH/public ./public
COPY --from=web $APP_PATH/server/onboarding ./server/onboarding
# Emails read the translations from the working directory.
COPY --from=web $APP_PATH/shared/i18n/locales ./shared/i18n/locales
COPY --from=web $APP_PATH/node_modules ./node_modules
COPY --from=web $APP_PATH/package.json ./package.json

ENV WEB_ROOT=$APP_PATH \
    PORT=3000 \
    SIDECAR_URL=http://127.0.0.1:3002

VOLUME /var/lib/outline/data

USER nodejs

HEALTHCHECK --interval=1m --start-period=1m --start-interval=2s CMD node -e "fetch('http://127.0.0.1:'+process.env.PORT+'/api/health').then(r=>process.exit(r.ok?0:1),()=>process.exit(1))"

EXPOSE 3000
CMD ["sh", "-c", "exec outline-pocketbase serve --http=0.0.0.0:$PORT --dir=/var/lib/outline/data"]
