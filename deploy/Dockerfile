# Mini Workflow application image: React frontend + Go server.
# Build: docker build -f deploy/Dockerfile -t mini-workflow:local .

FROM oven/bun:1-alpine AS web
WORKDIR /src/web
COPY web/package.json web/bun.lock ./
RUN bun install --frozen-lockfile
COPY web/ ./
RUN bun run build

FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mini-workflow ./cmd/server

FROM alpine:3.22
RUN apk add --no-cache ca-certificates git tzdata
WORKDIR /app
COPY --from=build /out/mini-workflow /app/mini-workflow
COPY --from=web /src/web/dist /app/web/dist
ENV WB_ADDR=:8080 \
    WB_DIST=/app/web/dist \
    WB_DB=/data/mini-workflow.db
EXPOSE 8080
ENTRYPOINT ["/app/mini-workflow"]
