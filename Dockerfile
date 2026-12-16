FROM ghcr.io/jdx/mise:2026.10.4-debian AS build
WORKDIR /src
COPY .mise.toml go.mod go.sum ./
RUN mise trust && mise install && mise exec -- go mod download
COPY cmd ./cmd
COPY db ./db
COPY internal ./internal
RUN CGO_ENABLED=0 mise exec -- go build -trimpath -o /kb-mcp ./cmd/kb-mcp

FROM alpine:3.22
# Git powers changelog scans. BusyBox provides wget for the readiness probe.
RUN apk add --no-cache ca-certificates git tzdata \
    && adduser -D kb && mkdir /export && chown kb:kb /export
COPY --from=build /kb-mcp /usr/local/bin/kb-mcp
USER kb
WORKDIR /home/kb
ENTRYPOINT ["kb-mcp"]
CMD ["--http", "2137"]
