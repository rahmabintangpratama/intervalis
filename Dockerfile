FROM node:22-alpine AS ui-build
WORKDIR /src/ui
COPY ui/package.json ui/package-lock.json ./
RUN npm ci
COPY ui/ ./
RUN npm run build

FROM golang:1.25-alpine AS go-build
RUN apk add --no-cache ca-certificates
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . ./
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/core ./cmd/core
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/runner ./cmd/runner

FROM alpine:3.21 AS core
RUN apk add --no-cache ca-certificates && addgroup -S intervalis && adduser -S -G intervalis intervalis
WORKDIR /app
COPY --from=go-build /out/core /usr/local/bin/intervalis-core
COPY --from=ui-build /src/ui/dist /app/ui
RUN mkdir -p /var/lib/intervalis/artifacts && chown -R intervalis:intervalis /var/lib/intervalis
ENV UI_DIR=/app/ui CORE_LISTEN_ADDR=:8080
USER intervalis
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/intervalis-core"]

FROM docker:cli AS runner
COPY --from=go-build /out/runner /usr/local/bin/intervalis-runner
ENTRYPOINT ["/usr/local/bin/intervalis-runner"]
